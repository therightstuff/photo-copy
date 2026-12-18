package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type fakeBucketSetup struct {
	created, checked int
	err              error
}

func (f *fakeBucketSetup) Plan(_ context.Context, name string, create bool) (BucketPlan, error) {
	if create {
		name += "-generated"
	}
	return BucketPlan{Name: name, Region: "us-east-1", Account: "123456789012", Partition: "aws"}, nil
}
func (f *fakeBucketSetup) Create(context.Context, BucketPlan) error { f.created++; return f.err }
func (f *fakeBucketSetup) Check(context.Context, BucketPlan) error  { f.checked++; return f.err }

func TestWebStorageCreationRequiresConfirmationAndConnectsAfterPersistence(t *testing.T) {
	dir := t.TempDir()
	a, err := Open(t.Context(), Options{Workspace: dir, Library: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
		opts, profile, err := WorkspaceDestination(dir)
		if err != nil {
			t.Fatal(err)
		}
		if opts == nil || opts.CatalogVersion != 2 || opts.Bucket != "synthetic-generated" || opts.Table != "synthetic" || profile == nil || *profile != "default" {
			t.Errorf("web storage destination or default profile missing after close: %+v", opts)
		}
	})
	backend := newFake()
	provisioner := &fakeBucketSetup{}
	saved := false
	a.storage = &StorageManager{app: a, factory: func(context.Context, string) (BucketProvisioner, error) { return provisioner, nil }, save: func(o Options, p string) error {
		if o.Bucket != "synthetic-generated" || p != "default" {
			t.Error("wrong saved destination/profile")
		}
		saved = true
		return nil
	}, cloud: func(context.Context, Options) (Cloud, error) { return backend, nil }}
	host := "127.0.0.1:8787"
	handler := a.Handler(host)
	w := request(handler, "POST", "/api/storage/plan", host, "http://"+host, "secret", `{"create":true,"name":"synthetic","region":"us-east-1","table":"synthetic"}`)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"catalogVersion":2`) {
		t.Fatal("missing default v2 in review")
	}
	if provisioner.created != 0 || saved {
		t.Fatal("review caused side effects")
	}
	w = request(handler, "POST", "/api/storage/apply", host, "http://"+host, "secret", `{"id":"ignored","confirmed":false}`)
	if w.Code != 400 {
		t.Fatal("missing confirmation was accepted")
	}
	id := a.storage.pending.id
	w = request(handler, "POST", "/api/storage/apply", host, "http://"+host, "secret", fmt.Sprintf(`{"id":%q,"confirmed":true}`, id))
	if w.Code != 202 {
		t.Fatal(w.Body.String())
	}
	waitJob(t, a)
	if a.jobState().Error != "" || !saved || a.cloudClient() == nil || provisioner.created != 1 || provisioner.checked != 1 {
		t.Fatalf("incomplete connection: %+v", a.jobState())
	}
	if err := a.storage.Apply(id); err == nil {
		t.Fatal("replayed creation proposal")
	}
	if _, err := a.storage.Review(context.Background(), StorageRequest{Create: true, Name: "other", Region: "us-east-1", Table: "synthetic"}); err == nil {
		t.Fatal("allowed retargeting a bound workspace")
	}
}

func TestStorageFailuresDoNotSaveOrConnect(t *testing.T) {
	for _, create := range []bool{true, false} {
		t.Run(fmt.Sprint(create), func(t *testing.T) {
			a := openTest(t, nil)
			provisioner := &fakeBucketSetup{err: errors.New("synthetic permission failure")}
			saved := false
			a.storage = &StorageManager{app: a, factory: func(context.Context, string) (BucketProvisioner, error) { return provisioner, nil }, save: func(Options, string) error { saved = true; return nil }, cloud: func(context.Context, Options) (Cloud, error) {
				return newFake(), nil
			}}
			plan, err := a.storage.Review(context.Background(), StorageRequest{Create: create, Name: "synthetic", Region: "us-east-1", Table: "synthetic"})
			if err != nil {
				t.Fatal(err)
			}
			if err = a.storage.Apply(plan["id"].(string)); err != nil {
				t.Fatal(err)
			}
			waitJob(t, a)
			if saved || a.cloudClient() != nil || a.jobState().Error == "" {
				t.Fatal("failed setup was selected")
			}
			if !create && provisioner.created != 0 {
				t.Fatal("created a bucket during existing-bucket validation")
			}
		})
	}
}

type invalidCatalog struct{ *fakeCloud }

func (c *invalidCatalog) ValidateCatalog(context.Context) error {
	return errors.New("synthetic invalid table schema")
}

func TestStorageChecksCatalogBeforeCreatingBucket(t *testing.T) {
	a := openTest(t, nil)
	provisioner := &fakeBucketSetup{}
	a.storage = &StorageManager{app: a, factory: func(context.Context, string) (BucketProvisioner, error) { return provisioner, nil }, save: func(Options, string) error { t.Fatal("saved an invalid destination"); return nil }, cloud: func(context.Context, Options) (Cloud, error) { return &invalidCatalog{newFake()}, nil }}
	plan, err := a.storage.Review(context.Background(), StorageRequest{Create: true, Name: "synthetic", Region: "us-east-1", Table: "wrong-table"})
	if err != nil {
		t.Fatal(err)
	}
	if err = a.storage.Apply(plan["id"].(string)); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	if provisioner.created != 0 || a.cloudClient() != nil || a.jobState().Error == "" {
		t.Fatal("created a bucket before validating the catalog")
	}
}

func TestStorageSaveFailureKeepsOfflineWorkspaceAndReportsCreatedBucket(t *testing.T) {
	a := openTest(t, nil)
	provisioner := &fakeBucketSetup{}
	a.storage = &StorageManager{app: a, factory: func(context.Context, string) (BucketProvisioner, error) { return provisioner, nil }, save: func(Options, string) error { return errors.New("synthetic disk failure") }, cloud: func(context.Context, Options) (Cloud, error) { return newFake(), nil }}
	plan, err := a.storage.Review(context.Background(), StorageRequest{Create: true, Name: "synthetic", Region: "us-east-1", Table: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	if err = a.storage.Apply(plan["id"].(string)); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	if a.cloudClient() != nil || a.optionsSnapshot().Bucket != "" || !strings.Contains(a.jobState().Error, "synthetic-generated") {
		t.Fatalf("invalid failure recovery state: %+v", a.jobState())
	}
}

type creatingCatalog struct {
	*fakeCloud
	created int
	err     error
}

func (c *creatingCatalog) CreateCatalog(context.Context) error { c.created++; return c.err }

func TestWebStorageCreatesTableOnlyAfterConfirmation(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(fmt.Sprint(failure), func(t *testing.T) {
			a := openTest(t, nil)
			cloud := &creatingCatalog{fakeCloud: newFake()}
			if failure {
				cloud.err = errors.New("synthetic creation failure")
			}
			bucket := &fakeBucketSetup{}
			saved := false
			a.storage = &StorageManager{app: a, factory: func(context.Context, string) (BucketProvisioner, error) { return bucket, nil }, save: func(Options, string) error { saved = true; return nil }, cloud: func(context.Context, Options) (Cloud, error) { return cloud, nil }}
			host := "127.0.0.1:8787"
			h := a.Handler(host)
			w := request(h, "POST", "/api/storage/plan", host, "http://"+host, "", `{"create":true,"createTable":true,"name":"synthetic","region":"us-east-1","table":"synthetic"}`)
			if w.Code != 200 || cloud.created != 0 {
				t.Fatalf("review: %d %s", w.Code, w.Body.String())
			}
			w = request(h, "POST", "/api/storage/apply", host, "http://"+host, "", fmt.Sprintf(`{"id":%q,"confirmed":false}`, a.storage.pending.id))
			if w.Code != 400 || cloud.created != 0 {
				t.Fatal("created table without confirmation")
			}
			w = request(h, "POST", "/api/storage/apply", host, "http://"+host, "", fmt.Sprintf(`{"id":%q,"confirmed":true}`, a.storage.pending.id))
			if w.Code != 202 {
				t.Fatal(w.Body.String())
			}
			waitJob(t, a)
			if cloud.created != 1 {
				t.Fatal("table not created")
			}
			if failure {
				if saved || bucket.created != 0 || a.cloudClient() != nil || a.jobState().Error == "" {
					t.Fatal("table failure did not stop setup")
				}
			} else if !saved || bucket.created != 1 || a.cloudClient() == nil || a.jobState().Error != "" {
				t.Fatalf("setup failed: %+v", a.jobState())
			}
		})
	}
}
