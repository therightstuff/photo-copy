package catalog

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"
)

// StorageRequest describes the destination reviewed in the UI.
type StorageRequest struct {
	BackupDays     int32  `json:"backupDays"`
	CatalogVersion int    `json:"catalogVersion"`
	CreateTable    bool   `json:"createTable"`
	Create         bool   `json:"create"`
	Name           string `json:"name"`
	Region         string `json:"region"`
	Table          string `json:"table"`
}

type reviewedStorage struct {
	id          string
	expires     time.Time
	request     StorageRequest
	bucket      BucketPlan
	provisioner BucketProvisioner
}

// StorageManager owns reviewed, expiring setup proposals. Only Apply changes AWS/configuration.
type StorageManager struct {
	app     *App
	factory BucketFactory
	save    func(Options, string) error
	mu      sync.Mutex
	pending *reviewedStorage
	cloud   func(context.Context, Options) (Cloud, error)
}

// EnableStorageSetup enables the authenticated web setup flow before serving requests.
func (a *App) EnableStorageSetup(save func(Options, string) error) {
	a.storage = &StorageManager{app: a, factory: NewBucketSetup, save: save, cloud: func(ctx context.Context, o Options) (Cloud, error) {
		return NewDestinationCloud(ctx, o, "default")
	}}
}

// Review identifies the default profile and validates the local binding without creating resources.
func (s *StorageManager) Review(ctx context.Context, r StorageRequest) (map[string]any, error) {
	if r.BackupDays < 0 || r.BackupDays > 35 {
		return nil, fmt.Errorf("choose 1–35 recovery days or 0 to leave backups unchanged")
	}
	if r.CatalogVersion == 0 {
		r.CatalogVersion = 2
	}
	if r.CatalogVersion != 1 && r.CatalogVersion != 2 {
		return nil, fmt.Errorf("choose migration format v1 or v2")
	}
	if r.Region == "" || r.Name == "" || r.Table == "" {
		return nil, fmt.Errorf("bucket name/prefix, region and DynamoDB table are required")
	}
	if r.CreateTable && !regexp.MustCompile(`^[A-Za-z0-9_.-]{3,255}$`).MatchString(r.Table) {
		return nil, fmt.Errorf("new DynamoDB table names must be 3–255 letters, digits, underscores, hyphens or periods")
	}
	p, err := s.factory(ctx, r.Region)
	if err != nil {
		return nil, err
	}
	plan, err := p.Plan(ctx, r.Name, r.Create)
	if err != nil {
		return nil, err
	}
	opts := s.app.optionsSnapshot()
	opts.Region = r.Region
	opts.Bucket = plan.Name
	opts.Table = r.Table
	opts.CatalogVersion = r.CatalogVersion
	if err = s.app.store.CanBindDestination(destination(opts)); err != nil {
		return nil, err
	}
	id := rand.Text()
	s.mu.Lock()
	s.pending = &reviewedStorage{id: id, expires: time.Now().Add(10 * time.Minute), request: r, bucket: plan, provisioner: p}
	s.mu.Unlock()
	policy, err := httpsBucketPolicy(plan)
	if err != nil {
		return nil, err
	}
	return map[string]any{"backupDays": r.BackupDays, "catalogVersion": r.CatalogVersion, "accessNotice": StorageAccessNotice, "httpsPolicy": policy, "id": id, "bucket": plan, "create": r.Create, "createTable": r.CreateTable, "profile": "default", "table": r.Table, "requirements": BucketRequirements, "cost": "DynamoDB on-demand storage, reads and writes incur AWS charges. S3 storage, requests and verification downloads incur AWS charges. Versioning retains older versions and increases storage usage."}, nil
}

// Apply consumes one reviewed proposal and schedules provisioning/validation, then connects the catalog.
func (s *StorageManager) Apply(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pending
	if p == nil || p.id != id || time.Now().After(p.expires) {
		return fmt.Errorf("storage proposal expired or was replaced; review the settings again")
	}
	err := s.app.start("Configure storage", func(ctx context.Context) (result error) {
		opts := s.app.optionsSnapshot()
		opts.Region = p.bucket.Region
		opts.Bucket = p.bucket.Name
		opts.Table = p.request.Table
		opts.CatalogVersion = p.request.CatalogVersion
		if err := s.app.store.CanBindDestination(destination(opts)); err != nil {
			return err
		}
		cloud, err := s.cloud(ctx, opts)
		if err != nil {
			return fmt.Errorf("prepare access to bucket %s and its catalog: %w", p.bucket.Name, err)
		}
		if p.request.CreateTable {
			creator, ok := cloud.(interface{ CreateCatalog(context.Context) error })
			if !ok {
				return fmt.Errorf("catalog creation is unavailable")
			}
			if err = creator.CreateCatalog(ctx); err != nil {
				return err
			}
			defer func() {
				if result != nil {
					result = fmt.Errorf("table %s was created and was not deleted; use the existing-table option when retrying setup: %w", opts.Table, result)
				}
			}()
		}
		if err = cloud.ValidateCatalog(ctx); err != nil {
			return err
		}

		if c, ok := cloud.(*AWSCloud); ok && opts.CatalogVersion == 2 {
			c.identity = opts.galleryIdentity
			if err = c.identify(ctx); err != nil {
				return err
			}
			opts.galleryIdentity = c.identity
		}
		if p.request.BackupDays > 0 {
			if _, err = ensureBackups(ctx, cloud, p.request.BackupDays); err != nil {
				return err
			}
		}
		if p.request.Create {
			if err := p.provisioner.Create(ctx, p.bucket); err != nil {
				return err
			}
		}
		if err := p.provisioner.Check(ctx, p.bucket); err != nil {
			return fmt.Errorf("bucket %s has not been selected; finish the required properties and retry the existing-bucket flow: %w", p.bucket.Name, err)
		}

		if err = s.save(opts, "default"); err != nil {
			return fmt.Errorf("bucket %s is ready but saving startup choices failed; retry with this existing bucket: %w", p.bucket.Name, err)
		}
		if err = s.app.store.bindDestination(destination(opts), true, opts.galleryIdentity); err != nil {
			return fmt.Errorf("settings were saved but the workspace could not be linked; retry Storage setup using the existing bucket and table: %w", err)
		}
		s.app.stateMu.Lock()
		s.app.opts.DefaultProfile = true
		s.app.opts.Region = opts.Region
		s.app.opts.Bucket = opts.Bucket
		s.app.opts.Table = opts.Table
		s.app.opts.CatalogVersion = opts.CatalogVersion
		s.app.opts.galleryIdentity = opts.galleryIdentity
		s.app.cloud = cloud
		s.app.stateMu.Unlock()
		s.app.recoverWrites(ctx, cloud)
		return nil
	})
	if err == nil {
		s.pending = nil
	}
	return err
}

func (a *App) storageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/storage/credentials", a.checkCredentials)
	mux.HandleFunc("GET /api/storage/backup-role", a.backupRole)
	mux.HandleFunc("POST /api/storage/backup-role", a.createBackupRole)
	mux.HandleFunc("GET /api/storage/gallery", a.galleryConfig)
	mux.HandleFunc("POST /api/storage/snapshot", a.snapshot)
	mux.HandleFunc("GET /api/storage/backups", a.connectedBackups)
	mux.HandleFunc("POST /api/storage/backups", a.connectedBackups)
	mux.HandleFunc("GET /api/storage", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"enabled": a.storage != nil, "options": a.optionsSnapshot(), "requirements": BucketRequirements})
	})
	mux.HandleFunc("POST /api/storage/plan", func(w http.ResponseWriter, r *http.Request) {
		if a.storage == nil {
			http.Error(w, "Storage setup is unavailable", http.StatusServiceUnavailable)
			return
		}
		var body StorageRequest
		if !decode(w, r, &body) {
			return
		}
		plan, err := a.storage.Review(r.Context(), body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, plan)
	})
	mux.HandleFunc("POST /api/storage/apply", func(w http.ResponseWriter, r *http.Request) {
		if a.storage == nil {
			http.Error(w, "Storage setup is unavailable", http.StatusServiceUnavailable)
			return
		}
		var body struct {
			ID        string `json:"id"`
			Confirmed bool   `json:"confirmed"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !body.Confirmed {
			http.Error(w, "Review and confirm the storage proposal before applying it", http.StatusBadRequest)
			return
		}
		accepted(w, a.storage.Apply(body.ID))
	})
}

// Read the generation as text so JavaScript cannot round a large counter.
func (a *App) galleryConfig(w http.ResponseWriter, r *http.Request) {
	opts, cloud := a.storageSnapshot()
	c, ok := cloud.(*AWSCloud)
	if !ok || opts.CatalogVersion != 2 || c.identity == "" {
		http.Error(w, "Connect a v2 catalog first", http.StatusConflict)
		return
	}
	control, _, err := c.control(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	generation, err := attrNumber(control, "generation")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]string{"bucket": opts.Bucket, "table": opts.Table, "prefix": opts.Prefix, "library": opts.Library, "catalogId": attrText(control, "catalogId"), "generation": strconv.FormatUint(generation, 10)})
}
