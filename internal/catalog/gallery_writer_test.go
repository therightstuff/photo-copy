package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type galleryRow = map[string]json.RawMessage

func wireString(value string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"S":%q}`, value))
}

func wireNumber(n int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"N":"%d"}`, n))
}

func wireKey(sk string) galleryRow {
	return galleryRow{"PK": wireString("LIBRARY#test"), "SK": wireString(sk)}
}

func wireText(row galleryRow, name string) string {
	var attr struct{ S string }
	if json.Unmarshal(row[name], &attr) != nil {
		return ""
	}
	return attr.S
}

type galleryAction struct {
	Key, Item                 galleryRow
	ConditionExpression       string
	ExpressionAttributeNames  map[string]string
	ExpressionAttributeValues galleryRow
}

type galleryTransactionItem struct {
	Put, Delete, Update, ConditionCheck *galleryAction
}

// Callers serialize requests and injected gallery changes under the same mutex.
type galleryTable struct {
	failRead                string
	partialList             bool
	mu                      sync.Mutex
	acquired                func()
	rows                    map[string]galleryRow
	sequence                int
	before                  func([]galleryTransactionItem)
	published               func([]galleryTransactionItem)
	dropAcquire, dropCommit bool
}

func newGalleryTable(sequence int) *galleryTable {
	control := wireKey("CONTROL")
	control["schemaVersion"] = wireNumber(2)
	control["generation"] = wireNumber(1)
	control["catalogId"] = wireString("original")
	control["state"] = wireString("ready")
	control["sequence"] = wireNumber(sequence)
	return &galleryTable{sequence: sequence, rows: map[string]galleryRow{"CONTROL": control}}
}

func (g *galleryTable) claim(id, owner string) bool {
	sk := "WRITE#" + id
	if g.rows[sk] != nil {
		return false
	}
	lock := wireKey(sk)
	lock["owner"] = wireString(owner)
	lock["leaseUntil"] = wireNumber(1)
	lock["attempt"] = wireNumber(3)
	g.rows[sk] = lock
	return true
}

func (g *galleryTable) owner(id string) string {
	return wireText(g.rows["WRITE#"+id], "owner")
}

func (g *galleryTable) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-amz-json-1.0")
	var in struct {
		Key, ExclusiveStartKey galleryRow
		ConsistentRead         bool
		TransactItems          []galleryTransactionItem
		ClientRequestToken     string
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		t.Error(err)
		return
	}
	out := map[string]any{}
	switch r.Header.Get("X-Amz-Target") {
	case "DynamoDB_20120810.DescribeTable":
		_, _ = fmt.Fprint(w, browseDescription)
		return
	case "DynamoDB_20120810.GetItem":
		if !in.ConsistentRead || wireText(in.Key, "PK") != wireText(g.rows["CONTROL"], "PK") {
			t.Error("unscoped or eventually consistent GetItem")
		}
		if g.failRead != "" && wireText(in.Key, "SK") == g.failRead {
			w.WriteHeader(400)
			out["__type"] = "AccessDeniedException"
			break
		}
		if row := g.rows[wireText(in.Key, "SK")]; row != nil {
			out["Item"] = row
		}
	case "DynamoDB_20120810.Query":
		if g.partialList {
			if len(in.ExclusiveStartKey) != 0 {
				w.WriteHeader(400)
				out["__type"] = "AccessDeniedException"
			} else {
				out["Items"] = []galleryRow{}
				out["LastEvaluatedKey"] = wireKey("MEDIA#" + strings.Repeat("a", 64))
			}
			break
		}
		items := []galleryRow{}
		for key, row := range g.rows {
			if strings.HasPrefix(key, "MEDIA#") {
				items = append(items, row)
			}
		}
		out["Items"] = items
	case "DynamoDB_20120810.TransactWriteItems":
		if in.ClientRequestToken == "" {
			t.Error("missing transaction token")
		}
		actions := in.TransactItems
		if g.before != nil {
			g.before(actions)
		}
		if !g.apply(t, actions) {
			w.WriteHeader(400)
			out["__type"] = "TransactionCanceledException"
		} else if (actions[0].Update != nil && g.dropCommit) || (actions[1].Put != nil && len(actions) == 2 && g.dropAcquire) {
			if actions[0].Update != nil {
				g.dropCommit = false
			} else {
				g.dropAcquire = false
			}
			panic(http.ErrAbortHandler)
		}
	default:
		t.Errorf("unexpected operation %s", r.Header.Get("X-Amz-Target"))
	}
	if err := json.NewEncoder(w).Encode(out); err != nil {
		t.Error(err)
	}
}

// Evaluate the equality and absence conditions used by the writer before
// applying any actions. A failed owner check must also roll back CONTROL.
func (g *galleryTable) apply(t *testing.T, actions []galleryTransactionItem) bool {
	seen := map[string]bool{}
	for _, item := range actions {
		a := item.Put
		if a == nil {
			a = item.Delete
		}
		if a == nil {
			a = item.Update
		}
		if a == nil {
			a = item.ConditionCheck
		}
		key := a.Key
		if item.Put != nil {
			key = a.Item
		}
		sk := wireText(key, "SK")
		if wireText(key, "PK") != wireText(g.rows["CONTROL"], "PK") || sk == "" || seen[sk] {
			t.Errorf("invalid or duplicate target %s", sk)
			return false
		}
		seen[sk] = true
		row := g.rows[sk]
		checked := map[string]bool{}
		for _, expr := range strings.Split(a.ConditionExpression, " AND ") {
			if expr == "" {
				continue
			}
			if expr == "attribute_not_exists(PK)" {
				if row != nil {
					return false
				}
				checked["absent"] = true
				continue
			}
			left, right, ok := strings.Cut(expr, "=")
			left = strings.TrimSpace(left)
			if attr := a.ExpressionAttributeNames[left]; attr != "" {
				left = attr
			}
			value := a.ExpressionAttributeValues[strings.TrimSpace(right)]
			if !ok || value == nil {
				t.Errorf("unsupported condition %s", expr)
				return false
			}
			if !bytes.Equal(row[left], value) {
				return false
			}
			checked[left] = true
		}
		switch {
		case sk == "CONTROL":
			if !checked["state"] || !checked["generation"] || !checked["catalogId"] || !checked["schemaVersion"] || checked["sequence"] != (item.Update != nil) {
				t.Errorf("invalid control condition %s", a.ConditionExpression)
			}
		case strings.HasPrefix(sk, "WRITE#"):
			if item.Put != nil {
				if !checked["absent"] || !strings.HasPrefix(wireText(key, "owner"), "PRODUCER#") || key["browsePK"] != nil || key["browseSK"] != nil {
					t.Errorf("unsafe lock %s", key)
				}
			} else if !checked["owner"] {
				t.Error("missing owner condition")
			}
		case strings.HasPrefix(sk, "MEDIA#"):
			if !checked["revision"] && !checked["absent"] {
				t.Error("unguarded media")
			}
		case strings.HasPrefix(sk, "CHANGE#"):
			if !checked["absent"] {
				t.Error("mutable change")
			}
		}
	}
	if !seen["CONTROL"] {
		t.Error("missing CONTROL")
	}
	if update := actions[0].Update; update != nil {
		id := strings.TrimPrefix(wireText(actions[1].Put.Item, "SK"), "MEDIA#")
		if !seen["WRITE#"+id] || actions[len(actions)-1].Delete == nil || !bytes.Equal(update.ExpressionAttributeValues[":next"], wireNumber(g.sequence+1)) {
			t.Error("invalid publication")
		}
		g.sequence++
		g.rows["CONTROL"]["sequence"] = wireNumber(g.sequence)
		if g.published != nil {
			g.published(actions)
		}
	} else if len(actions) != 2 || actions[0].ConditionCheck == nil {
		t.Error("invalid lock transaction")
	}
	for _, item := range actions {
		if item.Put != nil {
			g.rows[wireText(item.Put.Item, "SK")] = item.Put.Item
		}
		if item.Delete != nil {
			delete(g.rows, wireText(item.Delete.Key, "SK"))
		}
	}
	return true
}

func (g *galleryTable) client(t *testing.T) *AWSCloud {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		var acquired func()
		func() {
			defer g.mu.Unlock()
			g.serve(t, w, r)
			if g.acquired != nil && r.Header.Get("X-Amz-Target") == "DynamoDB_20120810.TransactWriteItems" {
				acquired, g.acquired = g.acquired, nil
			}
		}()
		if acquired != nil {
			acquired()
		}
	}))
	t.Cleanup(server.Close)
	cfg := aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}, RetryMaxAttempts: 1}
	return &AWSCloud{version: 2, table: "gallery", library: "test", ddb: dynamodb.NewFromConfig(cfg, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(server.URL) })}
}

func (g *galleryTable) change(id, revision string) galleryRow {
	g.sequence++
	g.rows["CONTROL"]["sequence"] = wireNumber(g.sequence)
	sk := fmt.Sprintf("CHANGE#%020d", g.sequence)
	row := wireKey(sk)
	row["revision"] = wireString(revision)
	row["id"] = wireString(id)
	g.rows[sk] = row
	return row
}

func (g *galleryTable) remove(id, revision string) {
	change := g.change(id, revision)
	change["deleted"] = json.RawMessage(`{"BOOL":true}`)
	removed := wireKey("REMOVED#" + id)
	removed["sequence"] = wireNumber(g.sequence)
	removed["revision"] = wireString(revision)
	g.rows["REMOVED#"+id] = removed
	delete(g.rows, "MEDIA#"+id)
	for sk := range g.rows {
		if strings.HasPrefix(sk, "FACET#"+id+"#") {
			delete(g.rows, sk)
		}
	}
}

func TestGalleryProducerWins(t *testing.T) {
	a := Asset{ID: strings.Repeat("a", 64), Revision: "first"}
	g := newGalleryTable(0)
	acquired := make(chan struct{})
	resume := make(chan struct{})
	g.acquired = func() { close(acquired); <-resume }
	c := g.client(t)
	done := make(chan error, 1)
	go func() { done <- c.Save(t.Context(), a, "") }()
	select {
	case err := <-done:
		t.Fatalf("writer stopped before acquisition: %v", err)
	case <-acquired:
	}
	g.mu.Lock()
	owner := g.owner(a.ID)
	if !strings.HasPrefix(owner, "PRODUCER#") || g.claim(a.ID, "PURGE#other") {
		t.Error("purge stole producer lock")
	}
	g.mu.Unlock()
	contender := a
	contender.Revision = "second"
	if err := c.Save(t.Context(), contender, ""); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("second producer: %v", err)
	}
	other := Asset{ID: strings.Repeat("b", 64), Revision: "independent"}
	if err := c.Save(t.Context(), other, ""); err != nil {
		t.Error(err)
	}
	g.mu.Lock()
	if g.owner(a.ID) != owner || g.sequence != 1 || g.rows["MEDIA#"+a.ID] != nil {
		t.Error("first writer disturbed")
	}
	g.mu.Unlock()
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sequence != 2 || g.owner(a.ID) != "" || wireText(g.rows["MEDIA#"+a.ID], "revision") != "first" || wireText(g.rows["MEDIA#"+other.ID], "revision") != "independent" {
		t.Fatal("unexpected catalog after contention")
	}
}

func TestGallerySaveForeignOwner(t *testing.T) {
	for _, tc := range []struct{ owner, want string }{{"PURGE#expired", "busy"}, {"PRODUCER#other", "busy"}, {"PURGE#", "malformed"}, {"", "malformed"}} {
		t.Run(tc.owner, func(t *testing.T) {
			a := Asset{ID: strings.Repeat("b", 64), Revision: "candidate"}
			g := newGalleryTable(2)
			g.claim(a.ID, tc.owner)
			c := g.client(t)
			if err := c.Save(t.Context(), a, ""); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Save: %v", err)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.rows["WRITE#"+a.ID] == nil || g.owner(a.ID) != tc.owner || g.sequence != 2 || g.rows["MEDIA#"+a.ID] != nil {
				t.Fatal("foreign claim changed")
			}
		})
	}
}

func TestGalleryLostReplies(t *testing.T) {
	for _, phase := range []string{"acquire", "commit", "competing sequence"} {
		t.Run(phase, func(t *testing.T) {
			a := Asset{ID: strings.Repeat("a", 64), Revision: "saved"}
			g := newGalleryTable(0)
			g.dropAcquire = phase == "acquire"
			g.dropCommit = phase == "commit"
			want := 1
			if phase == "competing sequence" {
				want = 2
				g.before = func(actions []galleryTransactionItem) {
					if actions[0].Update != nil {
						g.before = nil
						g.change(strings.Repeat("b", 64), "other")
					}
				}
			}
			c := g.client(t)
			for range 2 {
				if err := c.Save(t.Context(), a, ""); err != nil {
					t.Fatal(err)
				}
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			log := g.rows[fmt.Sprintf("CHANGE#%020d", want)]
			if g.dropAcquire || g.dropCommit || g.sequence != want || g.owner(a.ID) != "" || wireText(log, "revision") != "saved" || wireText(g.rows["MEDIA#"+a.ID], "revision") != "saved" {
				t.Fatalf("incorrect reconciliation %+v", g.rows)
			}
		})
	}
}

func TestGallerySaveRejectsRemovalHistory(t *testing.T) {
	for _, marker := range []string{`{"BOOL":true}`, `{"S":"false"}`} {
		t.Run(marker, func(t *testing.T) {
			a := Asset{ID: strings.Repeat("c", 64), Revision: "same"}
			g := newGalleryTable(0)
			g.before = func(actions []galleryTransactionItem) {
				if actions[0].Update != nil {
					g.before = nil
					delete(g.rows, "WRITE#"+a.ID)
					g.claim(a.ID, "PURGE#successor")
					g.remove(a.ID, a.Revision)
					g.rows["CHANGE#00000000000000000001"]["deleted"] = json.RawMessage(marker)
				}
			}
			c := g.client(t)
			if err := c.Save(t.Context(), a, ""); err == nil {
				t.Fatal("removal proved producer save")
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.sequence != 1 || g.owner(a.ID) != "PURGE#successor" || g.rows["MEDIA#"+a.ID] != nil {
				t.Fatal("removal overwritten")
			}
		})
	}
}

func TestGalleryConditionalOwnership(t *testing.T) {
	for _, phase := range []string{"acquire", "publish", "release"} {
		t.Run(phase, func(t *testing.T) {
			a := Asset{ID: strings.Repeat("a", 64), Revision: "saved"}
			g := newGalleryTable(0)
			expected := ""
			owner := "PURGE#successor"
			if phase == "release" {
				expected = "stale"
			}
			g.before = func(actions []galleryTransactionItem) {
				switch {
				case phase == "acquire":
					g.rows["CONTROL"]["generation"] = wireNumber(2)
					owner = ""
				case phase == "publish" && actions[0].Update != nil, phase == "release" && actions[1].Delete != nil:
					delete(g.rows, "WRITE#"+a.ID)
					g.claim(a.ID, owner)
				default:
					return
				}
				g.before = nil
			}
			c := g.client(t)
			if err := c.Save(t.Context(), a, expected); err == nil {
				t.Fatal("accepted stale transaction")
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.before != nil || g.sequence != 0 || g.owner(a.ID) != owner || g.rows["MEDIA#"+a.ID] != nil {
				t.Fatal("conditional write failed to protect successor")
			}
		})
	}
}

func TestGalleryRefreshAndDeliberateReimport(t *testing.T) {
	g := newGalleryTable(0)
	c := g.client(t)
	c.bucket = "synthetic"
	var versions [][]byte
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/configuration/thumbnails.json") {
			w.WriteHeader(404)
			_, _ = fmt.Fprint(w, "<Error><Code>NoSuchKey</Code></Error>")
			return
		}
		if r.URL.Path == "/synthetic" || r.URL.Path == "/synthetic/" {
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/synthetic/photo-copy/test/media/")
		requests++
		if !strings.HasPrefix(g.owner(id), "PRODUCER#") {
			t.Errorf("unclaimed original %s %s", r.Method, id)
		}
		switch r.Method {
		case "HEAD":
			if len(versions) == 0 {
				w.WriteHeader(404)
			}
		case "PUT":
			if len(versions) != 0 || r.Header.Get("If-None-Match") != "*" {
				t.Error("unsafe original write")
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			versions = append(versions, data)
			w.Header().Set("ETag", `"synthetic"`)
		case "GET":
			if len(versions) == 0 {
				w.WriteHeader(404)
				return
			}
			_, _ = w.Write(versions[len(versions)-1])
		default:
			t.Errorf("unexpected S3 %s", r.Method)
		}
	}))
	defer server.Close()
	cfg := aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}
	c.s3 = s3.NewFromConfig(cfg, func(o *s3.Options) { o.BaseEndpoint = aws.String(server.URL); o.UsePathStyle = true })
	opts := Options{Workspace: t.TempDir(), CatalogVersion: 2, Region: cfg.Region, Library: c.library, Bucket: c.bucket, Table: c.table}
	app, err := Open(t.Context(), opts, c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()
	i := readySource(t, app)
	ids := []string{i.ID}
	migrate := func() {
		t.Helper()
		if err := app.Migrate(ids); err != nil {
			t.Fatal(err)
		}
		waitJob(t, app)
	}
	refresh := func() {
		t.Helper()
		if err := app.Refresh(); err != nil {
			t.Fatal(err)
		}
		waitJob(t, app)
	}
	migrate()
	old := onlyItem(t, app)
	if !old.Migrated || old.CloudRevision == "" {
		t.Fatalf("initial migration: %+v", app.jobState())
	}
	if err := app.Edit(ids, "Keep this", []string{"tag"}); err != nil {
		t.Fatal(err)
	}
	draft := onlyItem(t, app)

	g.mu.Lock()
	if len(versions) != 1 || string(versions[0]) != "synthetic media" || g.sequence != 1 || !g.claim(i.ID, "PURGE#pending") {
		t.Fatal("invalid state before removal")
	}
	g.rows["MEDIA#"+i.ID]["cloudTrashed"] = json.RawMessage(`{"BOOL":true}`)
	g.remove(i.ID, old.CloudRevision)
	requests = 0
	g.partialList = true
	g.mu.Unlock()

	refresh()
	if app.jobState().Error == "" || onlyItem(t, app).CloudRevision != old.CloudRevision {
		t.Fatal("partial listing cleared local state")
	}
	g.mu.Lock()
	g.partialList = false
	g.failRead = "MEDIA#" + i.ID
	g.mu.Unlock()
	refresh()
	if app.jobState().Error == "" || onlyItem(t, app).CloudRevision != old.CloudRevision {
		t.Fatal("failed absence check cleared local state")
	}
	g.mu.Lock()
	g.failRead = ""
	g.mu.Unlock()
	if err := app.Resolve(i.ID, true); err != nil {
		t.Fatal(err)
	}
	waitJob(t, app)
	if !strings.Contains(app.jobState().Error, "no longer exists") || onlyItem(t, app).Revision != draft.Revision {
		t.Fatalf("resolved missing item: %+v", app.jobState())
	}
	refresh()
	local := onlyItem(t, app)
	if app.jobState().Error != "" || local.Migrated || local.CloudRevision != "" || !local.Dirty || !local.Ready || !local.Edited || local.Category != draft.Category || !slices.Equal(local.Tags, draft.Tags) || !slices.Equal(local.Paths, draft.Paths) || local.Revision != draft.Revision {
		t.Fatalf("refresh lost edits: %+v %+v", local, app.jobState())
	}

	migrate()
	if app.jobState().Error == "" {
		t.Fatal("migrated while purge pending")
	}
	batches := pendingBatches(t, app)
	if len(batches) != 1 {
		t.Fatalf("expected pending retry: %+v", batches)
	}
	g.mu.Lock()
	if requests != 0 || g.owner(i.ID) != "PURGE#pending" || g.sequence != 2 {
		t.Fatal("touched purging file")
	}
	versions = nil
	delete(g.rows, "WRITE#"+i.ID)
	g.mu.Unlock()
	submitMigration(t, app, ids, batches[0].ID, http.StatusAccepted)
	waitJob(t, app)
	if app.jobState().Error == "" {
		t.Fatal("retried queue recreated removed item")
	}
	if err := c.Save(t.Context(), old.Asset, ""); err == nil {
		t.Fatal("stale direct save recreated removed item")
	}
	if err := c.Ensure(t.Context(), old.Asset, nil); err == nil {
		t.Fatal("stale Ensure accepted removed item")
	}
	g.mu.Lock()
	if requests != 0 || g.sequence != 2 || g.owner(i.ID) != "" {
		t.Fatal("stale replay touched cloud state")
	}
	g.mu.Unlock()

	migrate()
	fresh := onlyItem(t, app)
	if !fresh.Migrated || fresh.CloudRevision == "" || fresh.CloudRevision == old.CloudRevision || fresh.CloudRevision == draft.Revision || fresh.Revision != fresh.CloudRevision || fresh.Category != draft.Category || !fresh.Ready {
		t.Fatalf("re-import failed: %+v %+v", fresh, app.jobState())
	}
	if err := c.Save(t.Context(), old.Asset, old.CloudRevision); err == nil {
		t.Fatal("stale revision accepted after re-import")
	}
	data, err := os.ReadFile(filepath.Join(app.root.Name(), "photo.png"))
	if err != nil || string(data) != "synthetic media" {
		t.Fatalf("local source changed: %v", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(versions) != 1 || !bytes.Equal(data, versions[0]) || g.sequence != 3 || g.owner(i.ID) != "" || wireText(g.rows["MEDIA#"+i.ID], "revision") != fresh.CloudRevision {
		t.Fatal("wrong remote result")
	}
	for n, want := range []string{old.CloudRevision, old.CloudRevision, fresh.CloudRevision} {
		log := g.rows[fmt.Sprintf("CHANGE#%020d", n+1)]
		if wireText(log, "revision") != want || wireText(log, "id") != i.ID || (string(log["deleted"]) == `{"BOOL":true}`) != (n == 1) {
			t.Fatalf("unexpected change %d: %s", n+1, log)
		}
	}
	removed := g.rows["REMOVED#"+i.ID]
	if wireText(removed, "revision") != old.CloudRevision || !bytes.Equal(removed["sequence"], wireNumber(2)) {
		t.Fatal("lost removal receipt")
	}
}

func TestGalleryLibraryIsolation(t *testing.T) {
	id := strings.Repeat("f", 64)
	first := newGalleryTable(0)
	first.claim(id, "PURGE#first")
	other := newGalleryTable(0)
	other.rows["CONTROL"]["PK"] = wireString("LIBRARY#other")
	c := other.client(t)
	c.library = "other"
	if err := c.Save(t.Context(), Asset{ID: id, Revision: "other"}, ""); err != nil {
		t.Fatal(err)
	}
	other.mu.Lock()
	defer other.mu.Unlock()
	if wireText(other.rows["MEDIA#"+id], "PK") != "LIBRARY#other" || first.owner(id) != "PURGE#first" || other.owner(id) != "" {
		t.Fatal("cross-library write")
	}
}

func TestGalleryUnreadableClaim(t *testing.T) {
	g := newGalleryTable(0)
	a := Asset{ID: strings.Repeat("f", 64), Revision: "pending"}
	g.dropAcquire = true
	g.failRead = writePrefix + a.ID
	if err := g.client(t).Save(t.Context(), a, ""); !errors.Is(err, errUnsafeWrite) {
		t.Fatalf("unconfirmed owner: %v", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sequence != 0 || !strings.HasPrefix(g.owner(a.ID), producerPrefix) {
		t.Fatal("lost unconfirmed claim")
	}
}
