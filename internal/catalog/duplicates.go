package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/briandeitte/photo-copy/internal/media"
	bolt "go.etcd.io/bbolt"
)

// Change the version when media.PayloadHash changes which bytes it hashes.
// Full-file IDs remain valid across path changes, edits to labels and reimports.
const payloadBucket = "media-payload-v1"

// lookupPayloads fills the requested IDs in one read transaction and removes misses.
func (s *Store) lookupPayloads(ctx context.Context, keys map[string]string) error {
	s.payloadMu.Lock()
	defer s.payloadMu.Unlock()
	return s.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte(payloadBucket))
		for id := range keys {
			if err := ctx.Err(); err != nil {
				return err
			}
			hash := s.pendingPayloads[id]
			if hash == "" {
				hash = string(bucket.Get([]byte(id)))
			}
			if validID(hash) {
				keys[id] = hash
			} else {
				delete(keys, id)
			}
		}
		return nil
	})
}

// Share pending hashes with live gallery scans before a batch reaches disk.
// Do not hold the cache lock or a database transaction while reading media.
func (s *Store) cachePayload(id, hash string) error {
	s.payloadMu.Lock()
	defer s.payloadMu.Unlock()
	s.pendingPayloads[id] = hash
	if len(s.pendingPayloads) < 128 && time.Since(s.lastPayloadSave) < 2*time.Second {
		return nil
	}
	return s.flushPayloadsLocked()
}

func (s *Store) flushPayloads() error {
	s.payloadMu.Lock()
	defer s.payloadMu.Unlock()
	return s.flushPayloadsLocked()
}

func (s *Store) flushPayloadsLocked() error {
	if len(s.pendingPayloads) == 0 {
		return nil
	}
	err := s.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte(payloadBucket))
		for id, hash := range s.pendingPayloads {
			if err := bucket.Put([]byte(id), []byte(hash)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	clear(s.pendingPayloads)
	s.lastPayloadSave = time.Now()
	return nil
}

// The browser opts into newline-delimited progress records followed by
// the usual gallery response. Other callers still receive a single object.
type scanProgress struct {
	Checked int    `json:"checked"`
	Total   int    `json:"total"`
	Cached  int    `json:"cached"`
	Skipped int    `json:"skipped"`
	Groups  int    `json:"groups"`
	File    string `json:"file"`
}

func streamScan(w http.ResponseWriter) func(scanProgress) error {
	w.Header().Set("Content-Type", "application/x-ndjson")
	encoder := json.NewEncoder(w)
	controller := http.NewResponseController(w)
	var last time.Time
	return func(progress scanProgress) error {
		if progress.Checked != progress.Total && time.Since(last) < 250*time.Millisecond {
			return nil
		}
		if err := encoder.Encode(map[string]scanProgress{"progress": progress}); err != nil {
			return err
		}
		last = time.Now()
		return controller.Flush()
	}
}

// Group before pagination. The selected gallery sort breaks ties within a hash.
func (a *App) duplicateGroups(ctx context.Context, items []Item, keys map[string]string, report func(scanProgress) error) (result []Item, err error) {
	select {
	case a.scanGate <- struct{}{}:
		defer func() { <-a.scanGate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	for _, item := range items {
		keys[item.ID] = ""
	}
	if err := a.store.lookupPayloads(ctx, keys); err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, a.store.flushPayloads()) }()
	groups := make(map[string][]int)
	var hashes []string
	var linked []int
	add := func(key string, i int) {
		groups[key] = append(groups[key], i)
		if len(groups[key]) == 2 {
			hashes = append(hashes, key)
		}
	}
	progress := scanProgress{Total: len(items), Cached: len(keys)}
	for i, item := range items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key, cached := keys[item.ID]
		if report != nil {
			progress.Checked, progress.Groups, progress.File = i, len(hashes), ""
			if !cached {
				progress.File = item.Name
			}
			if err := report(progress); err != nil {
				return nil, err
			}
		}
		if !cached {
			key = a.contentHash(ctx, item)
			if key != "" {
				keys[item.ID] = key
				if err := a.store.cachePayload(item.ID, key); err != nil {
					return nil, err
				}
			}
		}
		if len(item.ManualDuplicates) > 0 {
			linked = append(linked, i)
			if key == "" {
				// A manual match needs no local media or cached payload.
				key = "item:" + item.ID
				keys[item.ID] = key
			}
		}
		if key == "" {
			progress.Skipped++
			continue
		}
		add(key, i)
	}
	if len(linked) > 0 {
		if err := mergeDuplicateLinks(ctx, items, linked, keys); err != nil {
			return nil, err
		}
		// Rebuild in gallery sort order after joining content groups.
		clear(groups)
		hashes = hashes[:0]
		for i, item := range items {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if key := keys[item.ID]; key != "" {
				add(key, i)
			}
		}
	}
	if report != nil {
		progress.Checked, progress.Groups, progress.File = len(items), len(hashes), ""
		if err := report(progress); err != nil {
			return nil, err
		}
	}
	slices.Sort(hashes)
	result = []Item{}
	for _, key := range hashes {
		for _, i := range groups[key] {
			result = append(result, items[i])
		}
	}
	return result, ctx.Err()
}

func (a *App) contentHash(ctx context.Context, item Item) string {
	if len(item.Paths) == 0 {
		return ""
	}
	// During import the gallery can include files in the staging directory.
	a.previewMu.RLock()
	var stage string
	if p := a.importing; p != nil && p.items[item.ID] != nil {
		stage = p.stage
	}
	a.previewMu.RUnlock()
	for _, path := range item.Paths {
		if ctx.Err() != nil {
			return ""
		}
		f, err := a.root.Open(filepath.Join(stage, path))
		if err != nil {
			continue
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() != item.Size {
			_ = f.Close()
			continue
		}
		key, readErr := media.PayloadHash(ctx, f, info.Size())
		if err := f.Close(); err != nil || readErr != nil {
			continue
		}
		return key
	}
	return ""
}

// mergeDuplicateLinks joins payload groups for visible pairs without changing
// the persisted content hashes. A stable representative keeps pagination deterministic.
func mergeDuplicateLinks(ctx context.Context, items []Item, linked []int, keys map[string]string) error {
	parent := make(map[string]string)
	root := func(key string) string {
		for parent[key] != "" {
			next := parent[key]
			if parent[next] != "" {
				parent[key] = parent[next]
			}
			key = next
		}
		return key
	}
	for _, i := range linked {
		if err := ctx.Err(); err != nil {
			return err
		}
		item := items[i]
		for _, peer := range item.ManualDuplicates {
			if keys[peer] == "" {
				continue
			}
			a, b := root(keys[item.ID]), root(keys[peer])
			if a != b {
				parent[max(a, b)] = min(a, b)
			}
		}
	}
	merged := make(map[string]bool)
	for k := range parent {
		merged[root(k)] = true
	}
	for id, key := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		if group := root(key); merged[group] {
			keys[id] = "manual:" + strings.TrimPrefix(group, "item:")
		}
	}
	return nil
}
