package catalog

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"time"

	bolt "go.etcd.io/bbolt"
)

const migrationBucket = "pending-migrations"

type pendingUpload struct {
	Batch    string
	Started  time.Time
	Position int
	Revision string
}

type resumeItem struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	position int
}

type resumeBatch struct {
	ID      string       `json:"id"`
	Started time.Time    `json:"started"`
	Count   int          `json:"count"`
	Items   []resumeItem `json:"items"`
}

// Validate and persist the whole selection before the first cloud request.
// A new batch ID invalidates stale prompts, even if the retry fails immediately.
func (s *Store) queueMigration(ctx context.Context, ids []string, resume, batch string) ([]string, int64, error) {
	var totalBytes int64
	started := time.Now().UTC()
	names := make([]string, len(ids))
	err := s.db.Update(func(tx *bolt.Tx) error {
		queue := tx.Bucket([]byte(migrationBucket))
		items := tx.Bucket([]byte("items"))
		for n, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			key := []byte(id)
			raw := items.Get(key)
			if raw == nil {
				return os.ErrNotExist
			}
			var item Item
			if err := decodeItem(raw, &item); err != nil {
				return err
			}
			if item.Trashed {
				return fmt.Errorf("restore trashed items before migrating")
			}
			names[n] = item.Name
			totalBytes += item.Size
			if resume != "" {
				var old pendingUpload
				if err := json.Unmarshal(queue.Get(key), &old); err != nil || old.Batch != resume || old.Revision != item.Revision || item.Conflict {
					return fmt.Errorf("migration has changed; reload to review the remaining items")
				}
			}
			entry := pendingUpload{Batch: batch, Started: started, Position: n, Revision: item.Revision}
			data, err := json.Marshal(entry)
			if err != nil {
				return err
			}
			if err := queue.Put(key, data); err != nil {
				return err
			}
		}
		return ctx.Err()
	})
	return names, totalBytes, err
}

// Update the queue in the same transaction as the local item checkpoint.
func checkpointUpload(tx *bolt.Tx, item Item, retry bool) error {
	queue := tx.Bucket([]byte(migrationBucket))
	key := []byte(item.ID)
	raw := queue.Get(key)
	if raw == nil {
		return nil
	}
	if item.Trashed || item.Conflict || (item.Migrated && !item.Dirty && item.Error == "") {
		return queue.Delete(key)
	}
	var entry pendingUpload
	if err := json.Unmarshal(raw, &entry); err != nil {
		return err
	}
	if entry.Revision == item.Revision {
		return nil
	}
	if !retry {
		// An edit after interruption requires a new, explicit selection.
		return queue.Delete(key)
	}
	// A gallery metadata write can assign a fresh revision before failing.
	entry.Revision = item.Revision
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return queue.Put(key, data)
}

func (s *Store) pendingMigrations(ctx context.Context) ([]resumeBatch, error) {
	batches := []resumeBatch{}
	indices := make(map[string]int)
	err := s.db.View(func(tx *bolt.Tx) error {
		items := tx.Bucket([]byte("items"))
		return tx.Bucket([]byte(migrationBucket)).ForEach(func(key, raw []byte) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			var entry pendingUpload
			if err := json.Unmarshal(raw, &entry); err != nil {
				return err
			}
			data := items.Get(key)
			if data == nil {
				return nil
			}
			var item Item
			if err := decodeItem(data, &item); err != nil {
				return err
			}
			if item.Trashed || item.Conflict || item.Revision != entry.Revision {
				return nil
			}
			index, ok := indices[entry.Batch]
			if !ok {
				index = len(batches)
				indices[entry.Batch] = index
				batches = append(batches, resumeBatch{ID: entry.Batch, Started: entry.Started})
			}
			batch := &batches[index]
			batch.Items = append(batch.Items, resumeItem{ID: item.ID, Name: item.Name, position: entry.Position})
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	for _, batch := range batches {
		slices.SortFunc(batch.Items, func(a, b resumeItem) int { return cmp.Compare(a.position, b.position) })
	}
	slices.SortFunc(batches, func(a, b resumeBatch) int { return b.Started.Compare(a.Started) })
	return batches, nil
}

func (a *App) controlMigration(jobID, action, warning string) error {
	a.jobMu.Lock()
	defer a.jobMu.Unlock()
	if a.job.ID != jobID || !a.job.Running || len(a.job.MigratingIDs) == 0 {
		return fmt.Errorf("migration is no longer running")
	}
	if prompt := a.job.MigrationWarning; prompt != nil || warning != "" {
		if prompt == nil || prompt.ID != warning || (action != "retry" && action != "stop") {
			return fmt.Errorf("migration warning has changed; check Activity")
		}
		if action == "stop" {
			a.job.Request = "stop"
			a.job.MigratingIDs = nil
		}
		a.job.MigrationWarning = nil
		a.migrationAnswer <- action
		a.migrationAnswer = nil
		return nil
	}
	switch action {
	case "pause", "stop":
		if a.job.Request != "" {
			return fmt.Errorf("migration is already finishing the current item")
		}
		a.job.Request = action
	case "continue":
		a.job.Request = ""
	default:
		return fmt.Errorf("unknown migration action")
	}
	return nil
}

func (s *Store) remainingIDs(ctx context.Context, batch string) ([]string, error) {
	batches, err := s.pendingMigrations(ctx)
	if err != nil {
		return nil, err
	}
	for _, b := range batches {
		if b.ID == batch {
			ids := make([]string, len(b.Items))
			for n, item := range b.Items {
				ids[n] = item.ID
			}
			return ids, nil
		}
	}
	return nil, fmt.Errorf("migration has changed; reload the remaining items")
}

func (s *Store) discardMigration(ctx context.Context, batch string, requirePending bool) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		queue := tx.Bucket([]byte(migrationBucket))
		var keys [][]byte
		if err := queue.ForEach(func(key, raw []byte) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			var entry pendingUpload
			if err := json.Unmarshal(raw, &entry); err != nil {
				return err
			}
			if entry.Batch == batch {
				keys = append(keys, slices.Clone(key))
			}
			return nil
		}); err != nil {
			return err
		}
		if requirePending && len(keys) == 0 {
			return fmt.Errorf("migration is no longer pending")
		}
		for _, key := range keys {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := queue.Delete(key); err != nil {
				return err
			}
		}
		return nil
	})
}
