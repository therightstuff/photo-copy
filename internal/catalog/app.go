package catalog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/briandeitte/photo-copy/internal/logging"
	"github.com/briandeitte/photo-copy/internal/media"
)

// Options binds a workspace to one library and cloud destination.
type Options struct {
	galleryIdentity string
	CatalogVersion  int
	DefaultProfile  bool `json:"-"`
	Workspace       string
	Region          string
	Bucket          string
	Table           string
	Library         string
	Prefix          string
}

// App coordinates serialized mutations and a durable local catalog.
type App struct {
	stateMu     sync.RWMutex
	scanGate    chan struct{} // Serialize scans so overlapping requests reuse completed work.
	storage     *StorageManager
	store       *Store
	root        *os.Root
	cloud       Cloud
	opts        Options
	ctx         context.Context
	cancel      context.CancelFunc
	gate        sync.Mutex
	previewMu   sync.RWMutex
	importing   *importPreview
	changes     changeHistory
	selections  selectionCache
	jobMu       sync.Mutex
	job         Job
	choice      chan string
	onIndex     func() // Optional notification before walking staged files.
	onDuplicate func() // Optional notification after publishing a prompt.
	logTail     []byte
	wg          sync.WaitGroup

	migrationAnswer    chan string
	onMigrationWarning func() // Optional notification after publishing a warning.
}

// Open creates a local application. Cloud can be nil for offline organization.
func Open(ctx context.Context, opts Options, cloud Cloud) (*App, error) {
	if opts.Library == "" || len(opts.Library) > 100 || strings.ContainsAny(opts.Library, "\r\n/") {
		return nil, fmt.Errorf("library must be 1–100 bytes without slashes or newlines")
	}
	if opts.CatalogVersion == 0 {
		opts.CatalogVersion = 1
	}
	if opts.CatalogVersion != 1 && opts.CatalogVersion != 2 {
		return nil, fmt.Errorf("unsupported catalog version")
	}
	opts.Prefix = normalizedPrefix(opts.Prefix)
	dest := destination(opts)
	if c, ok := cloud.(*AWSCloud); ok {
		c.version = opts.CatalogVersion
		saved, _, err := WorkspaceDestination(opts.Workspace)
		if err != nil {
			return nil, err
		}
		if saved != nil && saved.Bucket != "" {
			if dest != destination(*saved) {
				return nil, fmt.Errorf("workspace belongs to a different cloud destination; use a separate workspace")
			}
			c.identity = saved.galleryIdentity
			if c.version == 2 && c.identity == "" {
				return nil, fmt.Errorf("missing saved v2 catalog identity")
			}
		} else {
			if err = c.ValidateCatalog(ctx); err != nil {
				return nil, err
			}
			if c.version == 2 {
				if err = c.identify(ctx); err != nil {
					return nil, err
				}
			}
		}
		opts.galleryIdentity = c.identity
	}
	store, err := openStore(opts.Workspace, dest, opts.DefaultProfile, opts.galleryIdentity)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(opts.Workspace, "media")
	if err = os.MkdirAll(dir, 0700); err != nil {
		_ = store.Close()
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := repairImageNames(ctx, store, root); err != nil {
		return nil, errors.Join(err, root.Close(), store.Close())
	}
	jobs, err := store.history(true)
	if err != nil {
		return nil, errors.Join(err, root.Close(), store.Close())
	}
	ctx, cancel := context.WithCancel(ctx)

	app := &App{scanGate: make(chan struct{}, 1), store: store, root: root, cloud: cloud, opts: opts, ctx: ctx, cancel: cancel}
	if len(jobs) > 0 {
		app.job = jobs[0]
	}
	app.recoverWrites(ctx, cloud)
	return app, nil
}

// Close cancels work, waits for checkpointing, and releases the workspace.
func (a *App) Close() error {
	a.cancel()
	a.wg.Wait()
	return errors.Join(a.root.Close(), a.store.Close())
}

func revision() string { return rand.Text() }
func validID(id string) bool {
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == 32 && id == strings.ToLower(id)
}
func (a *App) objectKey(id string) string {
	return a.opts.Prefix + "/" + a.opts.Library + "/media/" + id
}

func (a *App) progress(done, total int) {
	a.jobMu.Lock()
	a.job.LastProgress = time.Now().Unix()
	a.job.Done = done
	a.job.Total = total
	a.jobMu.Unlock()
}
func (a *App) jobState() Job { a.jobMu.Lock(); defer a.jobMu.Unlock(); return a.job }

// ImportTakeout extracts media, then registers each content hash. It never uploads.
func (a *App) ImportTakeout(dir string) error {
	return a.startCatalogJob("Import Takeout", func(ctx context.Context) error {
		settings, err := a.configureSource(filepath.Base(filepath.Clean(dir)), dir)
		if err != nil {
			return err
		}
		for _, source := range settings.Sources {
			if source.ID == settings.Active {
				return a.importSource(ctx, source)
			}
		}
		return fmt.Errorf("takeout source was not saved")
	})
}

func (a *App) discover(ctx context.Context) (err error) {
	defer func() { err = errors.Join(err, a.store.flushPayloads()) }()
	batch := a.activityLogger().Batch("[catalog] Registering media", 0)
	err = fs.WalkDir(a.root.FS(), ".", func(path string, d fs.DirEntry, walkErr error) (fileErr error) {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() && filepath.Dir(path) == "." && strings.HasPrefix(path, ".takeout-") {
			return fs.SkipDir
		}
		if d.IsDir() || !d.Type().IsRegular() || !media.IsSupportedFile(path) {
			return nil
		}
		batch.Begin(filepath.Base(path))
		defer func() { batch.End(fileErr) }()
		fresh, err := a.catalogFile(ctx, a.root, path)
		if err != nil {
			return err
		}
		item, err := a.store.Get(fresh.ID)
		if errors.Is(err, os.ErrNotExist) {
			item = fresh
			if strings.HasPrefix(path, "sources/") {
				item.Title = filepath.ToSlash(filepath.Join(filepath.Dir(sourceRelativePath(path)), item.Name))
			}
		} else if err != nil {
			return err
		}
		if !slices.Contains(item.Paths, path) {
			item.Paths = append(item.Paths, path)
		}
		if fresh.Size == 0 {
			item.Error = fresh.Error
		}
		return a.store.Put(item)
	})
	if err == nil {
		batch.CompleteStream()
	}
	return err
}

func (a *App) catalogFile(ctx context.Context, root *os.Root, path string) (Item, error) {
	f, err := root.Open(path)
	if err != nil {
		return Item{}, err
	}
	name := media.ImageName(filepath.Base(path), io.NewSectionReader(f, 0, 12))
	id, size, readErr := hashReader(ctx, f)
	if readErr != nil {
		return Item{}, errors.Join(readErr, f.Close())
	}
	// The full-file ID lets us skip the extra payload pass on repeat imports.
	if err := a.indexPayload(ctx, f, id, size); err != nil {
		return Item{}, errors.Join(err, f.Close())
	}
	info, statErr := f.Stat()
	if err := errors.Join(statErr, f.Close()); err != nil {
		return Item{}, err
	}
	item := Item{Asset: Asset{ID: id, Name: name, Title: name, Size: size, Date: info.ModTime(), Tags: []string{}, Key: a.objectKey(id), Revision: revision()}, Dirty: true}
	if size == 0 {
		item.Error = "Empty media file; re-export or replace the source before migration"
	}
	return item, nil
}

func (a *App) indexPayload(ctx context.Context, f *os.File, id string, size int64) error {
	keys := map[string]string{id: ""}
	if err := a.store.lookupPayloads(ctx, keys); err != nil {
		return err
	}
	if keys[id] != "" {
		return nil
	}
	hash, err := media.PayloadHash(ctx, f, size)
	if err != nil || hash == "" {
		// Unsupported or damaged media can still be imported and retried later.
		return ctx.Err()
	}
	return a.store.cachePayload(id, hash)
}

const (
	maxTitleBytes       = 1024
	maxDescriptionBytes = 16384
)

// A bulk edit adds the entered tags to all selected items and preserves other
// per-item tags unless the editor explicitly removed them.
type bulkLabelEdit struct {
	KeepCategory bool     `json:"keepCategory"`
	RemoveTags   []string `json:"removeTags"`
}

type metadataEdit struct {
	Bulk        *bulkLabelEdit `json:"bulk,omitempty"`
	IDs         []string       `json:"ids"`
	Title       *string        `json:"title"`
	Description *string        `json:"description"`
	Date        *time.Time     `json:"date"`
	Category    string         `json:"category"`
	Tags        []string       `json:"tags"`
}

// Edit remembers manual labels; migrated records become dirty until synchronized.
func (a *App) Edit(ids []string, category string, tags []string) error {
	return a.edit(metadataEdit{IDs: ids, Category: category, Tags: tags})
}

func (a *App) edit(change metadataEdit) error {
	_, err := a.applyEdit(change)
	return err
}

func (a *App) applyEdit(change metadataEdit) ([]Item, error) {
	ids := change.IDs
	var removed map[string]bool
	if change.Bulk != nil {
		if len(ids) < 2 {
			return nil, fmt.Errorf("bulk labels require multiple items")
		}
		removed = make(map[string]bool, len(change.Bulk.RemoveTags))
		for _, tag := range change.Bulk.RemoveTags {
			removed[strings.ToLower(strings.TrimSpace(tag))] = true
		}
	}
	if (change.Title != nil || change.Description != nil || change.Date != nil) && len(ids) != 1 {
		return nil, fmt.Errorf("edit the title, description and date one item at a time")
	}
	if change.Date != nil && change.Date.IsZero() {
		return nil, fmt.Errorf("date must be a valid timestamp")
	}
	if change.Title != nil && len(*change.Title) > maxTitleBytes {
		return nil, fmt.Errorf("title must be at most %d bytes", maxTitleBytes)
	}
	if change.Description != nil && len(*change.Description) > maxDescriptionBytes {
		return nil, fmt.Errorf("description must be at most %d bytes", maxDescriptionBytes)
	}
	if !a.gate.TryLock() {
		return nil, fmt.Errorf("another operation is running")
	}
	defer a.gate.Unlock()
	clean, err := normalizeTags(change.Tags)
	if err != nil {
		return nil, err
	}
	category := strings.TrimSpace(change.Category)
	if len(category) > 100 {
		return nil, fmt.Errorf("category must be at most 100 bytes")
	}
	// Validate the whole selection before making changes.
	items := make([]Item, 0, len(ids))
	for _, id := range ids {
		i, e := a.store.Get(id)
		if e != nil {
			return nil, e
		}
		items = append(items, i)
	}
	var before []Item
	if len(items) <= undoLimit {
		before = slices.Clone(items)
	}
	for n := range items {
		if change.Title != nil {
			items[n].Title = strings.TrimSpace(*change.Title)
			if items[n].Title == "" {
				items[n].Title = items[n].Name
			}
		}
		if change.Description != nil {
			items[n].Description = strings.TrimSpace(*change.Description)
		}
		if change.Date != nil {
			items[n].Date = *change.Date
			items[n].DateEdited = true
		}
		if change.Bulk == nil {
			items[n].Tags = clean
		} else {
			merged := slices.Clone(clean)
			for _, tag := range items[n].Tags {
				tag = strings.ToLower(strings.TrimSpace(tag))
				if !removed[tag] && !slices.Contains(clean, tag) {
					merged = append(merged, tag)
				}
			}
			tags, err := normalizeTags(merged)
			if err != nil {
				return nil, err
			}
			items[n].Tags = tags
		}
		if change.Bulk == nil || !change.Bulk.KeepCategory {
			items[n].Category = category
		}
		items[n].Dirty = true
		items[n].Edited = true
		items[n].Ready = !items[n].ApprovalRevoked
		items[n].Revision = revision()
		items[n].Error = ""
	}
	if err := a.saveChange("edit details", before, items); err != nil {
		return nil, err
	}
	return items, nil
}

func (a *App) review(ids []string, action string) error {
	if !a.gate.TryLock() {
		return fmt.Errorf("another operation is running")
	}
	defer a.gate.Unlock()
	var selected map[string]bool
	if action == "mark-duplicates" || action == "unlink-duplicates" {
		selected = make(map[string]bool, len(ids))
		for _, id := range ids {
			selected[id] = true
		}
		if len(selected) < 2 || len(selected) != len(ids) {
			return fmt.Errorf("select at least two distinct items")
		}
	}
	var before, after []Item
	for _, id := range ids {
		item, err := a.store.Get(id)
		if err != nil {
			return err
		}
		original := item
		switch action {
		case "mark-duplicates", "unlink-duplicates":
			if item.Trashed {
				return fmt.Errorf("restore trashed items before changing duplicate links")
			}
			links := slices.Clone(item.ManualDuplicates)
			if action == "mark-duplicates" {
				// Link every pair so filtering or trashing one member leaves
				// the remaining duplicates connected.
				known := make(map[string]bool, len(links))
				for _, peer := range links {
					known[peer] = true
				}
				for _, peer := range ids {
					if peer != id && !known[peer] {
						links = append(links, peer)
					}
				}
			} else {
				links = slices.DeleteFunc(links, func(peer string) bool { return selected[peer] })
			}
			item.ManualDuplicates = links
		case "rotate-left", "rotate-right":
			degrees := 90
			if action == "rotate-left" {
				degrees = 270
			}
			item.Rotation = (item.Rotation + degrees) % 360
			item.Edited = true
			item.Dirty = true
			item.Revision = revision()
		case "trash", "restore":
			item.Trashed = action == "trash"
		case "ready", "unreviewed":
			if item.Trashed || (item.Migrated && action == "unreviewed") {
				return fmt.Errorf("only active, unmigrated media can change readiness")
			}
			item.Ready = action == "ready"
			item.ApprovalRevoked = !item.Ready
		default:
			return fmt.Errorf("unknown review action")
		}
		if !slices.Equal(item.ManualDuplicates, original.ManualDuplicates) || item.Rotation != original.Rotation || item.Ready != original.Ready || item.Trashed != original.Trashed {
			if len(ids) <= undoLimit {
				before = append(before, original)
			}
			after = append(after, item)
		}
	}
	if len(after) == 0 {
		return nil
	}
	return a.saveChange(action, before, after)
}

// Migrate uploads only selected items and saves their metadata after verification.
func (a *App) Migrate(ids []string) error {
	return a.migrate(ids, "")
}

func (a *App) migrate(ids []string, resume string) error {
	if a.cloudClient() == nil {
		return fmt.Errorf("cloud is not configured; restart with --bucket, --table and --region")
	}
	if !a.gate.TryLock() {
		return fmt.Errorf("another operation is running")
	}
	if resume != "" && ids == nil {
		var err error
		ids, err = a.store.remainingIDs(a.ctx, resume)
		if err != nil {
			a.gate.Unlock()
			return err
		}
	}
	batchID := revision()
	names, totalBytes, err := a.store.queueMigration(a.ctx, ids, resume, batchID)
	if err != nil {
		a.gate.Unlock()
		return fmt.Errorf("saving migration queue: %w", err)
	}
	a.changes.clear()
	ids = slices.Clone(ids)
	return a.startLocked("Migrate selection", ids, totalBytes, func(ctx context.Context) error {
		log := a.activityLogger()
		batch := log.Batch("[catalog] Migration", len(ids))
		cloud, validate := a.cloudClient().(*AWSCloud)
		var settings previewSettings
		a.setPhase("Migrating selected files")
		a.progress(0, len(ids))
		defer a.batchSummary(batch)
		for n := 0; ; {
			if err := ctx.Err(); err != nil {
				return err
			}
			// Claim the next item under the same lock as pause and stop requests.
			a.jobMu.Lock()
			control := a.job.Request
			if n == len(ids) || control != "" {
				a.job.MigratingIDs = nil
				a.job.MigratingID = ""
				a.job.Request = ""
				a.jobMu.Unlock()
				if control != "" && (n < len(ids) || batch.Failed > 0) {
					if control == "stop" {
						if err := a.store.discardMigration(ctx, batchID, false); err != nil {
							return err
						}
					}
					a.jobMu.Lock()
					a.job.Interruption = control
					a.jobMu.Unlock()
					return nil
				}
				break
			}
			if validate {
				a.jobMu.Unlock()
				a.setPhase("Validating cloud catalog before migration")
				a.jobMu.Lock()
				a.job.BatchCounts = batch.Counts()
				a.jobMu.Unlock()
				a.progress(0, len(ids))
				var err error
				if cloud.version == 2 {
					err = cloud.ValidateCatalog(ctx)
					if err == nil {
						settings, _, err = a.readPreviewSettings(ctx, cloud)
					}
				} else {
					err = cloud.checkFormat(ctx)
				}
				if err != nil {
					if a.pauseForCloud(ctx, err, batch) {
						continue
					}
					return err
				}
				validate = false
				a.setPhase("Migrating selected files")
				a.progress(0, len(ids))
				continue
			}
			id := ids[n]
			a.job.MigratingID = id
			a.job.MigratingIDs = ids[n:]
			a.jobMu.Unlock()
			batch.Begin(names[n])
			item, err := a.store.Get(id)
			if err != nil {
				batch.End(err)
				return err
			}
			err = a.migrateOne(ctx, &item, batch, settings, resume != "")
			if err != nil && !errors.Is(err, errUnsafeWrite) && a.pauseForCloud(ctx, err, batch) {
				continue
			}
			item.Error = ""
			if err != nil {
				item.Error = err.Error()
				if ctx.Err() == nil || errors.Is(err, errUnsafeWrite) {
					log.Error("[catalog] Migration failed for %q: %v", item.Name, err)
				}
			}
			if err := a.checkpointFile(ctx, item, err, batch); err != nil {
				return err
			}
			n++
		}
		if batch.Failed > 0 {
			return fmt.Errorf("%d items failed; their errors are shown in the catalog. Retry the selection after fixing them", batch.Failed)
		}
		return nil
	})
}

// Only count a file after its local checkpoint is durable. An individual
// request timeout is a failure unless the whole job has been cancelled.
func (a *App) checkpointFile(ctx context.Context, item Item, fileErr error, batch *logging.Batch) error {
	if err := a.store.putMany([]Item{item}, fileErr != nil); err != nil {
		if fileErr != nil {
			batch.Errors++
		}
		batch.Fail()
		return err
	}
	if fileErr != nil && ctx.Err() != nil {
		batch.End(ctx.Err())
		return ctx.Err()
	}
	if fileErr != nil {
		batch.Fail()
	} else {
		batch.End(nil)
	}
	return nil
}

func (a *App) migrateOne(ctx context.Context, item *Item, batch *logging.Batch, settings previewSettings, resuming bool) (err error) {
	if item.Size <= 0 {
		return fmt.Errorf("empty media cannot be migrated")
	}
	var f *os.File
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	var verified []string
	gallery, awsCloud := a.cloudClient().(*AWSCloud)
	v2 := awsCloud && gallery.version == 2
	// Rehash the selected local source. A stale hash must never label different bytes.
	for _, path := range item.Paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		candidate, err := a.root.Open(path)
		if err != nil {
			continue
		}
		id, n, err := hashReader(ctx, candidate)
		if err == nil && id == item.ID && n == item.Size {
			if _, err = candidate.Seek(0, 0); err != nil {
				_ = candidate.Close()
				return err
			}
			verified = append(verified, path)
			if f == nil {
				f = candidate
				if !v2 {
					break
				}
				continue
			}
		}
		_ = candidate.Close()
	}

	if v2 {
		kind := migrationWrite
		if resuming {
			kind = resumeWrite
		}
		ctx, err = gallery.beginWrite(ctx, a.store, item.ID, item.CloudRevision, kind)
		if err != nil {
			return err
		}
		defer func() { err = gallery.finishWrite(ctx, err) }()
		fresh, prepareErr := gallery.prepareWrite(ctx, *item, f != nil)
		if prepareErr != nil {
			return prepareErr
		}
		if fresh {
			item.Revision = activeWrite(ctx).Revision
			if err = a.store.putMany([]Item{*item}, true); err != nil {
				return err
			}
		}
	}
	batch.Step("ensuring and verifying cloud object")
	if err := a.cloudClient().Ensure(ctx, item.Asset, f); err != nil {
		item.Migrated = false
		return err
	}
	batch.Step("saving catalog metadata")
	// This is intentionally after S3 verification. A failed catalog write is retryable.
	if v2 {
		payload := ""
		if f != nil {
			payload, err = media.PayloadHash(ctx, f, item.Size)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				payload = ""
			}
		}
		err = gallery.saveGallery(ctx, item, verified, payload, func(row record) error {
			if len(outstanding(row)) == 0 {
				return nil
			}
			batch.Step("generating previews")
			if previewErr := gallery.generatePreviews(ctx, row, item.Asset, f, nil, settings); previewErr != nil {
				if errors.Is(previewErr, errUnsafeWrite) || migrationBlocker(previewErr) != "" {
					return previewErr
				}
				a.jobMu.Lock()
				a.job.Warnings++
				batch.Warnings++
				a.job.BatchCounts = batch.Counts()
				a.jobMu.Unlock()
				a.activityLogger().Warn("[catalog] Gallery previews incomplete for %q: %v. Run Backfill gallery previews to retry.", item.Name, previewErr)
			}
			return nil
		})
	} else {
		err = a.cloudClient().Save(ctx, item.Asset, item.CloudRevision)
	}
	if err != nil {
		item.Migrated = false
		return fmt.Errorf("S3 verified, DynamoDB save failed (refresh cloud to check for conflicts): %w", err)
	}
	if v2 && activeWrite(ctx).Phase == committed {
		item.committedOwner = activeWrite(ctx).Owner
	}
	item.CloudRevision = item.Revision
	item.Migrated = true
	item.Ready = true
	item.ApprovalRevoked = false
	item.Dirty = false
	item.Edited = false
	item.Conflict = false
	return nil
}

// Refresh reconciles the cloud catalog and object presence while preserving local edits.
func (a *App) Refresh() error {
	if a.cloudClient() == nil {
		return fmt.Errorf("cloud is not configured")
	}
	return a.startCatalogJob("Refresh cloud", func(ctx context.Context) error {
		a.setPhase("Reading cloud catalog")
		remote := map[string]Asset{}
		if err := a.cloudClient().List(ctx, func(asset Asset) error {
			if !a.validAsset(asset) {
				return fmt.Errorf("invalid cloud catalog record")
			}
			remote[asset.ID] = asset
			return nil
		}); err != nil {
			return err
		}
		local := []Item{}
		if err := a.store.Each(func(i Item) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			local = append(local, i)
			return nil
		}); err != nil {
			return err
		}
		reconcile := a.activityLogger().Batch("[catalog] Reconciling local records", len(local))
		for _, item := range local {
			if err := ctx.Err(); err != nil {
				return err
			}
			reconcile.Begin(item.Name)
			if _, ok := remote[item.ID]; !ok {
				if c, ok := a.cloudClient().(*AWSCloud); ok && c.version == 2 {
					row, err := c.readRecord(ctx, "MEDIA#"+item.ID)
					if err != nil {
						reconcile.End(err)
						return err
					}
					if err = c.checkFormat(ctx); err != nil {
						reconcile.End(err)
						return err
					}
					if len(row) > 0 {
						reconcile.End(nil)
						continue
					}
				}
				item.Migrated = false
				item.CloudRevision = ""
				item.Dirty = true
				if err := a.store.Put(item); err != nil {
					reconcile.End(err)
					return err
				}
			}
			reconcile.End(nil)
		}
		a.setPhase("Verifying cloud files")
		batch := a.activityLogger().Batch("[catalog] Cloud verification", len(remote))
		defer a.batchSummary(batch)
		a.progress(0, len(remote))
		for id, asset := range remote {
			if err := ctx.Err(); err != nil {
				return err
			}
			batch.Begin(asset.Name)
			item, err := a.store.Get(id)
			if errors.Is(err, os.ErrNotExist) {
				item = Item{Asset: asset}
			} else if err != nil {
				batch.End(err)
				return err
			}
			if item.Dirty && item.Edited && item.CloudRevision != asset.Revision && item.Revision != asset.Revision {
				item.Conflict = true
				item.Error = "Cloud metadata differs from local edits. Choose which metadata to keep."
			} else {
				item.Conflict = false
				if !item.Dirty || !item.Edited || item.Revision == asset.Revision {
					item.Asset = asset
					if asset.dateOrigin != "" {
						item.DateEdited = asset.dateOrigin == "manual"
					}
					item.Dirty = false
					item.Edited = false
				}
				item.CloudRevision = asset.Revision
				item.Error = ""
			}
			// Full byte verification also detects an object replaced outside this application.
			err = a.cloudClient().Verify(ctx, asset)
			if err != nil {
				item.Migrated = false
				item.Error = "Cloud object verification failed: " + err.Error()
				if ctx.Err() == nil {
					a.activityLogger().Error("[catalog] Verification failed for %q: %v", item.Name, err)
				}
			} else {
				item.Migrated = true
			}
			if err := a.checkpointFile(ctx, item, err, batch); err != nil {
				return err
			}
		}
		if batch.Failed > 0 {
			return fmt.Errorf("%d cloud objects could not be verified; see item errors", batch.Failed)
		}
		return nil
	})
}

// Resolve explicitly keeps local metadata or replaces it with the latest cloud metadata.
func (a *App) Resolve(id string, keepLocal bool) error {
	if a.cloudClient() == nil {
		return fmt.Errorf("cloud is not configured")
	}
	return a.start("Resolve metadata conflict", func(ctx context.Context) error {
		item, err := a.store.Get(id)
		if err != nil {
			return err
		}
		before := item
		found := false
		err = a.cloudClient().List(ctx, func(asset Asset) error {
			if asset.ID != id {
				return nil
			}
			if !a.validAsset(asset) {
				return fmt.Errorf("invalid cloud object key")
			}
			found = true
			if keepLocal {
				item.CloudRevision = asset.Revision
				item.Revision = revision()
				item.Dirty = true
				item.Edited = true
			} else {
				item.Asset = asset
				if asset.dateOrigin != "" {
					item.DateEdited = asset.dateOrigin == "manual"
				}
				item.CloudRevision = asset.Revision
				item.Dirty = false
				item.Edited = false
			}
			return nil
		})
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("cloud record no longer exists; refresh cloud")
		}
		item.Error = ""
		item.Conflict = false
		return a.saveChange("resolve conflict", []Item{before}, []Item{item})
	})
}

func destination(opts Options) string {
	fields := []string{opts.Region, opts.Bucket, opts.Table, opts.Library, opts.Prefix}
	if opts.Bucket != "" && opts.CatalogVersion == 2 {
		fields = append(fields, "v2")
	}
	data, _ := json.Marshal(fields)
	return string(data)
}
func (a *App) validAsset(asset Asset) bool {
	if asset.Rotation < 0 || asset.Rotation >= 360 || asset.Rotation%90 != 0 {
		return false
	}
	if !validID(asset.ID) || asset.Key != a.objectKey(asset.ID) || asset.Size < 0 || asset.Revision == "" || len(asset.Name) > 1024 || !media.IsSupportedFile(asset.Name) || len(asset.Category) > 100 ||
		len(asset.Title) > maxTitleBytes || len(asset.Description) > maxDescriptionBytes {
		return false
	}
	_, err := normalizeTags(asset.Tags)
	return err == nil
}

func (a *App) cloudClient() Cloud       { a.stateMu.RLock(); defer a.stateMu.RUnlock(); return a.cloud }
func (a *App) optionsSnapshot() Options { a.stateMu.RLock(); defer a.stateMu.RUnlock(); return a.opts }

func normalizedPrefix(prefix string) string {
	prefix = strings.Trim(prefix, "/")
	if prefix == "" {
		return "photo-copy"
	}
	return prefix
}

func (a *App) storageSnapshot() (Options, Cloud) {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	return a.opts, a.cloud
}
