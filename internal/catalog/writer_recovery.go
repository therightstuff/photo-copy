package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	bolt "go.etcd.io/bbolt"
)

const writerBucket = "gallery-writes"

func (w *galleryWrite) persist(phase string) error {
	w.Phase = phase
	if w.store == nil {
		return nil
	}
	data, err := json.Marshal(w)
	if err != nil {
		return err
	}
	return w.store.db.Update(func(tx *bolt.Tx) error { return tx.Bucket([]byte(writerBucket)).Put([]byte(w.Owner), data) })
}

func (w *galleryWrite) clear() error {
	if w.store == nil {
		return nil
	}
	return w.store.db.Update(func(tx *bolt.Tx) error { return tx.Bucket([]byte(writerBucket)).Delete([]byte(w.Owner)) })
}

func (w *galleryWrite) matchesChange(log record) bool {
	if w.Revision == "" || attrText(log, "id") != w.ID || attrText(log, "revision") != w.Revision {
		return false
	}
	deleted, exists := log["deleted"]
	flag, ok := deleted.(*dt.AttributeValueMemberBOOL)
	return !exists || (ok && !flag.Value)
}

func (a *App) recoverWrites(ctx context.Context, cloud Cloud) {
	c, ok := cloud.(*AWSCloud)
	if !ok || c.version != 2 {
		return
	}
	var writes []galleryWrite
	err := a.store.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(writerBucket)).ForEach(func(key, value []byte) error {
			var w galleryWrite
			if err := json.Unmarshal(value, &w); err != nil {
				return err
			}
			if w.Owner != string(key) || !validOwner(w.Owner, producerPrefix) || !validID(w.ID) || w.Request == "" {
				return errors.New("invalid producer recovery evidence")
			}
			w.store = a.store
			writes = append(writes, w)
			return nil
		})
	})
	var problems []error
	if err != nil {
		problems = append(problems, fmt.Errorf("cannot read gallery recovery journal: %w", err))
	}
	for i := range writes {
		if ctx.Err() != nil {
			break
		}
		w := &writes[i]
		if err := c.recoverWrite(ctx, w); err != nil {
			problems = append(problems, w.recoveryError(err))
		}
	}
	if len(problems) > 0 {
		a.reportRecovery(problems)
	}
}

// Live binding already has an Activity job. At startup, keep diagnostics
// separate from the last completed job and persist them before new work.
func (a *App) reportRecovery(problems []error) {
	a.jobMu.Lock()
	startup := !a.job.Running
	if startup {
		now := time.Now().UTC()
		a.job = Job{ID: fmt.Sprintf("%020d-%s", now.UnixNano(), revision()), Started: now, Kind: "Gallery write recovery", Error: "Check Activity for interrupted gallery writes"}
	}
	a.jobMu.Unlock()
	log := a.activityLogger()
	for _, err := range problems {
		log.Error("[catalog] %v", err)
	}
	if startup {
		a.jobMu.Lock()
		defer a.jobMu.Unlock()
		a.flushLog()
		if err := a.store.saveJob(a.job); err != nil {
			a.job.HistoryError = err.Error()
		}
	}
}

// Only a durable between-requests checkpoint in the exclusively reopened
// workspace permits release. A missing object or elapsed time proves nothing.
func (c *AWSCloud) recoverWrite(ctx context.Context, w *galleryWrite) error {
	host, err := os.Hostname()
	if err != nil {
		return err
	}
	if host == "" || host != w.Host || w.Workspace != w.store.db.Path() {
		return errors.New("workspace location changed")
	}
	_, sequence, err := c.writeControl(ctx, w)
	if err != nil {
		return err
	}
	lock, err := c.readRecord(ctx, writePrefix+w.ID)
	if err != nil {
		return err
	}
	owner := attrText(lock, "owner")
	media, err := c.readRecord(ctx, "MEDIA#"+w.ID)
	if err != nil {
		return err
	}
	removed, err := c.readRecord(ctx, "REMOVED#"+w.ID)
	if err != nil {
		return err
	}
	if len(removed) > 0 {
		n, err := attrNumber(removed, "sequence")
		if err != nil || n == 0 || n > sequence || attrText(removed, "revision") == "" {
			return errors.New("invalid gallery removal record")
		}
	}
	if len(lock) > 0 && !validOwner(owner, producerPrefix) && !validOwner(owner, "PURGE#") {
		return errors.New("invalid gallery lock")
	}
	if w.Change != "" {
		log, err := c.readRecord(ctx, w.Change)
		if err != nil {
			return err
		}
		if w.matchesChange(log) && owner != w.Owner {
			// Local metadata may have changed since the interrupted batch. Never
			// overwrite it based only on a receipt for an earlier revision.
			if attrText(media, "revision") == w.Revision {
				if err = w.checkpointRecovered(); err != nil {
					return err
				}
			}
			return w.clear()
		}
	}
	if strings.HasPrefix(owner, "PURGE#") {
		return errors.New("gallery owns cleanup; recover in the gallery")
	}
	if w.Phase == releasing && len(lock) == 0 {
		return w.clear()
	}
	if owner != w.Owner {
		return errors.New("cannot establish previous ownership")
	}
	if w.Phase != held && w.Phase != releasing {
		return errors.New("request settlement is unproven")
	}
	if attrText(media, "revision") != w.Expected || (len(media) > 0 && w.Expected == "") {
		return errors.New("catalog changed during interrupted operation")
	}
	return c.releaseWrite(ctx, w)
}

func (w *galleryWrite) checkpointRecovered() error {
	item, err := w.store.Get(w.ID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if item.CloudRevision != w.Expected {
		return nil
	}
	if w.Kind == migrationWrite || w.Kind == resumeWrite {
		if item.Revision != w.Revision {
			return fmt.Errorf("refresh cloud to reconcile revision %s", w.Revision)
		}
		item.Migrated = true
		item.Ready = true
		item.ApprovalRevoked = false
		item.Dirty = false
		item.Edited = false
		item.Conflict = false
		item.Error = ""
	} else if item.Revision == w.Expected {
		item.Revision = w.Revision
	}
	item.CloudRevision = w.Revision
	return w.store.Put(item)
}
