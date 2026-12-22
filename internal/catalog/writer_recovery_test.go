package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"
)

func TestReopenGalleryWriter(t *testing.T) {
	for _, phase := range []string{held, uploading, acquiring, committing, releasing, "foreign", "replacement", "published", "copied"} {
		t.Run(phase, func(t *testing.T) {
			g := newGalleryTable(0)
			c := g.client(t)
			c.bucket = "synthetic"
			opts := Options{Workspace: t.TempDir(), CatalogVersion: 2, Region: "us-east-1", Library: c.library, Bucket: c.bucket, Table: c.table}
			app, err := Open(t.Context(), opts, c)
			if err != nil {
				t.Fatal(err)
			}
			item := readySource(t, app)
			if _, _, err = app.store.queueMigration(t.Context(), []string{item.ID}, "", "batch"); err != nil {
				t.Fatal(err)
			}
			ctx, err := c.beginWrite(t.Context(), app.store, item.ID, "", migrationWrite)
			if err != nil {
				t.Fatal(err)
			}
			w := activeWrite(ctx)
			w.Revision = item.Revision
			want := w.Owner
			state := phase
			switch phase {
			case held, releasing:
				want = ""
			case "foreign":
				state = held
				want = "PURGE#successor"
				g.rows[writePrefix+item.ID]["owner"] = wireString(want)
			case "copied":
				state = held
				w.Workspace = "elsewhere"
			case "replacement":
				state = held
				g.rows["CONTROL"]["generation"] = wireNumber(2)
			case committing:
				w.Change = "CHANGE#00000000000000000001"
			case "published":
				state = committing
				want = ""
				delete(g.rows, writePrefix+item.ID)
				log := g.change(item.ID, item.Revision)
				w.Change = wireText(log, "SK")
				row := wireKey("MEDIA#" + item.ID)
				row["revision"] = wireString(item.Revision)
				g.rows["MEDIA#"+item.ID] = row
			}
			if err = w.persist(state); err != nil {
				t.Fatal(err)
			}
			if err = app.store.discardMigration(t.Context(), "batch", true); err != nil {
				t.Fatal(err)
			}
			if err = app.Close(); err != nil {
				t.Fatal(err)
			}
			app, err = Open(t.Context(), opts, c)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := app.Close(); err != nil {
					t.Error(err)
				}
			}()
			if want != "" {
				jobs, err := app.store.history(true)
				if err != nil || len(jobs) != 1 || jobs[0].Kind != "Gallery write recovery" {
					t.Fatalf("missing recovery activity %v %v", jobs, err)
				}
				page, _, err := app.filteredLog(t.Context(), jobs[0].ID, 1, "error", false)
				if err != nil || !strings.Contains(page.Text, item.ID) {
					t.Fatalf("missing item diagnostic %v %v", page, err)
				}
			}
			if got := g.owner(item.ID); got != want {
				t.Fatalf("owner %q, want %q", got, want)
			}
			if got := onlyItem(t, app).Migrated; got != (phase == "published") {
				t.Fatalf("recovered migration %v", got)
			}
			if err = app.store.db.View(func(tx *bolt.Tx) error {
				evidence := tx.Bucket([]byte(writerBucket)).Get([]byte(w.Owner))
				if (evidence != nil) != (want != "") {
					return errors.New("incorrect evidence retention")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestGalleryEnsureUploadOutcome(t *testing.T) {
	for _, outcome := range []string{"verified", "bad bytes", "cancel", "purge", "removed"} {
		t.Run(outcome, func(t *testing.T) {
			g := newGalleryTable(0)
			c := g.client(t)
			c.bucket = "synthetic"
			file, err := os.CreateTemp(t.TempDir(), "media")
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := file.Close(); err != nil {
					t.Error(err)
				}
			}()
			const content = "synthetic media"
			if _, err = file.WriteString(content); err != nil {
				t.Fatal(err)
			}
			if _, err = file.Seek(0, 0); err != nil {
				t.Fatal(err)
			}
			id, n, err := hashReader(t.Context(), file)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = file.Seek(0, 0); err != nil {
				t.Fatal(err)
			}
			a := Asset{ID: id, Name: "item.jpg", Revision: "local", Key: "media/" + id, Size: n}
			if outcome == "purge" {
				g.claim(id, "PURGE#pending")
			}
			if outcome == "removed" {
				g.remove(id, "old")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var uploaded string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				g.mu.Lock()
				defer g.mu.Unlock()
				if !strings.HasPrefix(g.owner(id), producerPrefix) || outcome == "removed" {
					t.Error("S3 accessed without eligible claim")
				}
				switch r.Method {
				case "HEAD":
					w.WriteHeader(http.StatusNotFound)
				case "PUT":
					data, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					uploaded = string(data)
					if outcome == "cancel" {
						cancel()
						<-r.Context().Done()
					}
				case "GET":
					if outcome == "bad bytes" {
						_, _ = fmt.Fprint(w, strings.Repeat("x", len(content)))
						return
					}
					_, _ = fmt.Fprint(w, uploaded)
				default:
					t.Errorf("unexpected %s", r.Method)
				}
			}))
			defer server.Close()
			c.s3 = s3.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}, func(o *s3.Options) { o.BaseEndpoint = aws.String(server.URL); o.UsePathStyle = true })
			err = c.Ensure(ctx, a, file)
			g.mu.Lock()
			defer g.mu.Unlock()
			if (err == nil) != (outcome == "verified") {
				t.Fatalf("Ensure returned %v", err)
			}
			owner := g.owner(id)
			switch outcome {
			case "cancel":
				if !errors.Is(err, errUnsafeWrite) || !strings.HasPrefix(owner, producerPrefix) {
					t.Fatalf("unsafe cancellation %q %v", owner, err)
				}
			case "purge":
				if owner != "PURGE#pending" || uploaded != "" {
					t.Fatal("purge disturbed")
				}
			case "removed":
				if owner != "" || uploaded != "" {
					t.Fatal("removed object recreated")
				}
			default:
				if owner != "" || uploaded != content {
					t.Fatalf("owner %q bytes %q", owner, uploaded)
				}
			}
		})
	}
}

func TestGalleryMultipartAbort(t *testing.T) {
	for _, failAbort := range []bool{false, true} {
		t.Run(fmt.Sprintf("abortFailure=%v", failAbort), func(t *testing.T) {
			g := newGalleryTable(0)
			c := g.client(t)
			c.bucket = "synthetic"
			file, err := os.CreateTemp(t.TempDir(), "multipart")
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := file.Close(); err != nil {
					t.Error(err)
				}
			}()
			if err = file.Truncate(17 << 20); err != nil {
				t.Fatal(err)
			}
			id, n, err := hashReader(t.Context(), file)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = file.Seek(0, 0); err != nil {
				t.Fatal(err)
			}
			var aborted bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Error(err)
				}
				g.mu.Lock()
				defer g.mu.Unlock()
				if !strings.HasPrefix(g.owner(id), producerPrefix) {
					t.Error("multipart work outside claim")
				}
				switch r.Method {
				case "HEAD":
					w.WriteHeader(404)
				case "POST":
					if !r.URL.Query().Has("uploads") {
						t.Error("completed failed upload")
					}
					_, _ = fmt.Fprint(w, "<InitiateMultipartUploadResult><UploadId>test-upload</UploadId></InitiateMultipartUploadResult>")
				case "PUT":
					w.WriteHeader(403)
					_, _ = fmt.Fprint(w, "<Error><Code>AccessDenied</Code></Error>")
				case "DELETE":
					if r.URL.Query().Get("uploadId") != "test-upload" {
						t.Error("wrong abort token")
					}
					aborted = true
					if failAbort {
						w.WriteHeader(403)
						_, _ = fmt.Fprint(w, "<Error><Code>AccessDenied</Code></Error>")
						return
					}
					w.WriteHeader(204)
				default:
					t.Errorf("unexpected %s", r.Method)
				}
			}))
			defer server.Close()
			c.s3 = s3.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}, func(o *s3.Options) { o.BaseEndpoint = aws.String(server.URL); o.UsePathStyle = true })
			err = c.Ensure(t.Context(), Asset{ID: id, Size: n, Key: "media/" + id, Name: "photo.jpg", Revision: "local"}, file)
			g.mu.Lock()
			defer g.mu.Unlock()
			if !aborted || err == nil || errors.Is(err, errUnsafeWrite) != failAbort || (g.owner(id) != "") != failAbort {
				t.Fatalf("abort=%v owner=%q err=%v", aborted, g.owner(id), err)
			}
		})
	}
}

func TestGalleryRestoreDuringSave(t *testing.T) {
	g := newGalleryTable(0)
	c := g.client(t)
	a := Asset{ID: strings.Repeat("a", 64), Revision: "first"}
	if err := c.Save(t.Context(), a, ""); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	row := g.rows["MEDIA#"+a.ID]
	row["cloudTrashed"] = json.RawMessage(`{"BOOL":true}`)
	g.before = func(actions []galleryTransactionItem) {
		if actions[0].Update == nil {
			return
		}
		g.before = nil
		row["cloudTrashed"] = json.RawMessage(`{"BOOL":false}`)
		row["revision"] = wireString("restored")
		g.change(a.ID, "restored")
	}
	g.mu.Unlock()
	a.Revision = "producer"
	if err := c.Save(t.Context(), a, "first"); err == nil {
		t.Fatal("overwrote Restore")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.owner(a.ID) != "" || g.sequence != 2 || wireText(g.rows["MEDIA#"+a.ID], "revision") != "restored" {
		t.Fatal("lost restored state")
	}
}

func TestGalleryWritePolicy(t *testing.T) {
	data, err := os.ReadFile("../../infra/catalog-v2-policy.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var policy struct {
		Statement []struct {
			Action    json.RawMessage
			Condition struct {
				Keys map[string][]string `json:"ForAllValues:StringEquals"`
				Null map[string]string
			}
		}
	}
	if err = json.Unmarshal(data, &policy); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"ConditionCheckItem", "GetItem", "PutItem", "UpdateItem", "DeleteItem", "Query"} {
		found := false
		for _, stmt := range policy.Statement {
			var actions []string
			if err := json.Unmarshal(stmt.Action, &actions); err != nil {
				var single string
				if err := json.Unmarshal(stmt.Action, &single); err != nil {
					t.Fatal(err)
				}
				actions = []string{single}
			}
			if !slices.Contains(actions, "dynamodb:"+action) {
				continue
			}
			found = true
			if !slices.Equal(stmt.Condition.Keys["dynamodb:LeadingKeys"], []string{"LIBRARY#personal"}) || stmt.Condition.Null["dynamodb:LeadingKeys"] != "false" {
				t.Fatalf("unscoped %s", action)
			}
		}
		if !found {
			t.Errorf("missing %s", action)
		}
	}
}

func TestGalleryJournalFailurePreventsAcquisition(t *testing.T) {
	g := newGalleryTable(0)
	c := g.client(t)
	store, err := OpenStore(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 64)
	if _, err = c.beginWrite(t.Context(), store, id, "", migrationWrite); !errors.Is(err, bolterrors.ErrDatabaseNotOpen) {
		t.Fatalf("journal failure: %v", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.owner(id) != "" || g.sequence != 0 {
		t.Fatal("acquired without journal")
	}
}
