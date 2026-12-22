// Package catalog implements the local migration catalog and its cloud mirror.
package catalog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Asset is the portable metadata stored in DynamoDB. ID is the media SHA-256.
type Asset struct {
	dateOrigin  string
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Rotation    int       `json:"rotation,omitempty"` // Clockwise degrees relative to the original preview.
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Size        int64     `json:"size"`
	Date        time.Time `json:"date"`
	Category    string    `json:"category"`
	Tags        []string  `json:"tags"`
	Key         string    `json:"key"`
	Revision    string    `json:"revision"`
}

// Item adds device-local paths and migration bookkeeping to an asset.
type Item struct {
	committedOwner  string
	ApprovalRevoked bool `json:"approvalRevoked,omitempty"`
	Ready           bool `json:"ready"`
	Trashed         bool `json:"trashed"`
	Asset
	Warnings      []string `json:"warnings,omitempty"`
	Paths         []string `json:"paths"`
	CloudRevision string   `json:"cloudRevision"`
	// ManualDuplicates holds workspace-local links to other catalog IDs.
	ManualDuplicates []string `json:"manualDuplicates,omitempty"`
	// GoogleCorrection records the date supplied by a trusted Takeout sidecar.
	GoogleCorrection *time.Time `json:"googleCorrection,omitempty"`
	DateEdited       bool       `json:"dateEdited,omitempty"`
	Edited           bool       `json:"edited"`
	Conflict         bool       `json:"conflict"`
	Migrated         bool       `json:"migrated"`
	Dirty            bool       `json:"dirty"`
	Error            string     `json:"error"`
}

// Store is an exclusively locked, transactional local catalog.
type Store struct {
	db              *bolt.DB
	payloadMu       sync.Mutex
	pendingPayloads map[string]string
	lastPayloadSave time.Time
}

// OpenStore opens or creates a private catalog bound to one destination.
func OpenStore(dir, destination string) (*Store, error) {
	return openStore(dir, destination, false, "")
}

func openStore(dir, destination string, defaultProfile bool, identity string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(filepath.Join(dir, "catalog.db"), 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	err = db.Update(func(tx *bolt.Tx) error {
		meta, e := tx.CreateBucketIfNotExists([]byte("meta"))
		if e != nil {
			return e
		}
		old := meta.Get([]byte("destination"))
		if old != nil && string(old) != destination && !canBindCloud(tx, old, []byte(destination)) {
			return fmt.Errorf("workspace belongs to a different cloud destination; use a separate workspace")
		}
		if e = saveDestination(meta, destination, defaultProfile, identity); e != nil {
			return e
		}
		for _, name := range []string{"activity", "activity-log", "pending-warnings", "vocabulary", migrationBucket, payloadBucket, writerBucket} {
			if _, e = tx.CreateBucketIfNotExists([]byte(name)); e != nil {
				return e
			}
		}
		// Older workspaces saved every tag ever used. Current tags come
		// directly from items, so only category history needs to persist.
		vocab := tx.Bucket([]byte("vocabulary"))
		var obsolete []string
		if e = vocab.ForEach(func(k, _ []byte) error {
			if strings.HasPrefix(string(k), "tag:") {
				obsolete = append(obsolete, string(k))
			}
			return nil
		}); e != nil {
			return e
		}
		for _, key := range obsolete {
			if e = vocab.Delete([]byte(key)); e != nil {
				return e
			}
		}
		_, e = tx.CreateBucketIfNotExists([]byte("items"))
		return e
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, pendingPayloads: make(map[string]string), lastPayloadSave: time.Now()}, nil
}

// Close releases the workspace lock.
func (s *Store) Close() error { return s.db.Close() }

// Get reads an asset by its content hash.
func (s *Store) Get(id string) (Item, error) {
	var item Item
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("items")).Get([]byte(id))
		if b == nil {
			return os.ErrNotExist
		}
		return decodeItem(b, &item)
	})
	return item, err
}

// Older workspaces and cloud records may have no title.
func decodeItem(data []byte, item *Item) error {
	if err := json.Unmarshal(data, item); err != nil {
		return err
	}
	if item.Migrated {
		item.Ready = true
	}
	if item.Title == "" {
		item.Title = item.Name
	}
	return nil
}

// Put atomically persists one asset.
func (s *Store) Put(item Item) error { return s.PutMany([]Item{item}) }

// PutMany commits a label batch and its category history in one transaction.
func (s *Store) PutMany(items []Item) error {
	return s.putMany(items, false)
}

func (s *Store) putMany(items []Item, retry bool) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		vocab := tx.Bucket([]byte("vocabulary"))
		for _, item := range items {
			// Bind pending warnings to the content hash in the same transaction
			// that saves the item. Two sources can share a hash or a basename.
			pending := tx.Bucket([]byte("pending-warnings"))
			for _, path := range item.Paths {
				key := []byte(filepath.ToSlash(path))
				raw := pending.Get(key)
				if raw == nil {
					continue
				}
				var messages []string
				if err := json.Unmarshal(raw, &messages); err != nil {
					return err
				}
				for _, message := range messages {
					if !slices.Contains(item.Warnings, message) {
						item.Warnings = append(item.Warnings, message)
					}
				}
				if err := pending.Delete(key); err != nil {
					return err
				}
			}
			data, err := json.Marshal(item)
			if err != nil {
				return err
			}
			if item.Category != "" {
				if err = vocab.Put([]byte("category:"+item.Category), []byte{1}); err != nil {
					return err
				}
			}
			if item.committedOwner != "" {
				if err = tx.Bucket([]byte(writerBucket)).Delete([]byte(item.committedOwner)); err != nil {
					return err
				}
			}
			if err = checkpointUpload(tx, item, retry); err != nil {
				return err
			}
			if err = tx.Bucket([]byte("items")).Put([]byte(item.ID), data); err != nil {
				return err
			}
		}
		return nil
	})
}

// Each reads a stable snapshot in hash order. Callbacks must not write the store.
func (s *Store) Each(fn func(Item) error) error {
	return s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("items")).ForEach(func(_, v []byte) error {
			var i Item
			if err := decodeItem(v, &i); err != nil {
				return err
			}
			return fn(i)
		})
	})
}

func normalizeTags(tags []string) ([]string, error) {
	if len(tags) > 50 {
		return nil, fmt.Errorf("at most 50 tags are allowed")
	}
	clean := []string{}
	for _, tag := range tags {
		tag = strings.ToLower(strings.TrimSpace(tag))
		if len(tag) > 80 {
			return nil, fmt.Errorf("tags must be at most 80 bytes")
		}
		if tag != "" && !slices.Contains(clean, tag) {
			clean = append(clean, tag)
		}
	}
	slices.Sort(clean)
	return clean, nil
}

// SavedCategories includes categories no longer assigned to any item.
func (s *Store) SavedCategories() (categories []string, err error) {
	categories = []string{}
	err = s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("vocabulary")).ForEach(func(k, _ []byte) error {
			key := string(k)
			if v, ok := strings.CutPrefix(key, "category:"); ok {
				categories = append(categories, v)
			}
			return nil
		})
	})
	return
}

func validDestinationFields(f []string) bool {
	return len(f) == 5 || (len(f) == 6 && f[5] == "v2" && f[1] != "")
}

func canBindCloud(tx *bolt.Tx, old, next []byte) bool {
	var a, b []string
	if json.Unmarshal(old, &a) != nil || json.Unmarshal(next, &b) != nil || len(a) != 5 || !validDestinationFields(b) {
		return false
	}
	if a[0] != "" || a[1] != "" || a[2] != "" || b[0] == "" || b[1] == "" || b[2] == "" || a[3] != b[3] || a[4] != b[4] {
		return false
	}
	bucket := tx.Bucket([]byte("items"))
	if bucket == nil {
		return true
	}
	return bucket.ForEach(func(_, v []byte) error {
		var item Item
		if err := json.Unmarshal(v, &item); err != nil {
			return err
		}
		if item.CloudRevision != "" || item.Migrated {
			return fmt.Errorf("already linked")
		}
		return nil
	}) == nil
}

// TakeoutDirectory returns the last source directory selected in this workspace.
func (s *Store) TakeoutDirectory() (string, error) {
	var dir string
	err := s.db.View(func(tx *bolt.Tx) error {
		dir = string(tx.Bucket([]byte("meta")).Get([]byte("takeout-directory")))
		return nil
	})
	return dir, err
}

// CanBindDestination checks whether a destination can be selected without retargeting a bound workspace.
func (s *Store) CanBindDestination(next string) error {
	return s.db.View(func(tx *bolt.Tx) error { return checkDestination(tx, next) })
}

// BindDestination atomically records the first cloud destination, or the existing one.
func (s *Store) BindDestination(next string, defaultProfile bool) error {
	return s.bindDestination(next, defaultProfile, "")
}
func (s *Store) bindDestination(next string, defaultProfile bool, identity string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		if err := checkDestination(tx, next); err != nil {
			return err
		}
		return saveDestination(tx.Bucket([]byte("meta")), next, defaultProfile, identity)
	})
}

func saveDestination(meta *bolt.Bucket, next string, defaultProfile bool, identity string) error {
	if identity != "" {
		key := []byte("galleryIdentity")
		if old := meta.Get(key); old != nil && string(old) != identity {
			return fmt.Errorf("gallery catalog identity or generation changed")
		}
		if err := meta.Put(key, []byte(identity)); err != nil {
			return err
		}
	}
	if err := meta.Put([]byte("destination"), []byte(next)); err != nil {
		return err
	}
	profile := ""
	if defaultProfile {
		profile = "default"
	}
	return meta.Put([]byte("profile"), []byte(profile))
}

func checkDestination(tx *bolt.Tx, next string) error {
	meta := tx.Bucket([]byte("meta"))
	if meta == nil {
		return fmt.Errorf("catalog.db is not a photo-copy workspace")
	}
	old := meta.Get([]byte("destination"))
	if string(old) != next && !canBindCloud(tx, old, []byte(next)) {
		return fmt.Errorf("workspace belongs to a different cloud destination; launch with a separate --workspace for a new bucket or catalog")
	}
	return nil
}

// CheckWorkspaceDestination rejects retargeting before terminal setup creates a bucket.
func CheckWorkspaceDestination(opts Options) error {
	opts.Prefix = normalizedPrefix(opts.Prefix)
	return inspectWorkspace(opts.Workspace, func(tx *bolt.Tx) error { return checkDestination(tx, destination(opts)) })
}

// WorkspaceDestination reads an existing binding without creating a workspace.
// A nil profile indicates a legacy workspace that only saved the profile on the host.
func WorkspaceDestination(dir string) (opts *Options, profile *string, err error) {
	err = inspectWorkspace(dir, func(tx *bolt.Tx) error {
		meta := tx.Bucket([]byte("meta"))
		if meta == nil {
			return fmt.Errorf("catalog.db is not a photo-copy workspace")
		}
		var fields []string
		if json.Unmarshal(meta.Get([]byte("destination")), &fields) != nil || !validDestinationFields(fields) {
			return fmt.Errorf("invalid workspace destination")
		}
		version := 1
		if len(fields) == 6 {
			version = 2
		}
		opts = &Options{galleryIdentity: string(meta.Get([]byte("galleryIdentity"))), CatalogVersion: version, Workspace: dir, Region: fields[0], Bucket: fields[1], Table: fields[2], Library: fields[3], Prefix: fields[4]}
		if raw := meta.Get([]byte("profile")); raw != nil {
			value := string(raw)
			if value != "" && value != "default" {
				return fmt.Errorf("invalid workspace profile preference")
			}
			profile = &value
		}
		return nil
	})
	return opts, profile, err
}

func inspectWorkspace(dir string, inspect func(*bolt.Tx) error) error {
	path := filepath.Join(dir, "catalog.db")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if err != nil {
		return fmt.Errorf("inspect workspace (stop any running instance first): %w", err)
	}
	defer func() { _ = db.Close() }()
	return db.View(inspect)
}

// Queue warnings before discovery so cancellation and resumed imports cannot
// lose metadata issues for files already recorded in the extraction log.
func (s *Store) queueWarnings(warnings map[string][]string) error {
	if len(warnings) == 0 {
		return nil
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("pending-warnings"))
		for path, messages := range warnings {
			data, err := json.Marshal(messages)
			if err != nil {
				return err
			}
			if err = b.Put([]byte(path), data); err != nil {
				return err
			}
		}
		return nil
	})
}
