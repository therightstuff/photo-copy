package catalog

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const browseDescription = `{"Table":{"TableStatus":"ACTIVE","KeySchema":[{"AttributeName":"PK","KeyType":"HASH"},{"AttributeName":"SK","KeyType":"RANGE"}],"AttributeDefinitions":[{"AttributeName":"PK","AttributeType":"S"},{"AttributeName":"SK","AttributeType":"S"},{"AttributeName":"browsePK","AttributeType":"S"},{"AttributeName":"browseSK","AttributeType":"S"}],"GlobalSecondaryIndexes":[{"IndexName":"Browse","IndexStatus":"ACTIVE","Projection":{"ProjectionType":"KEYS_ONLY"},"KeySchema":[{"AttributeName":"browsePK","KeyType":"HASH"},{"AttributeName":"browseSK","KeyType":"RANGE"}]}]}}`

func TestGalleryMigration(t *testing.T) {
	var mu sync.Mutex
	var reads int
	g := newGalleryTable(9)
	g.published = func(actions []galleryTransactionItem) {
		if len(actions) != 56 {
			t.Errorf("expected 56 actions, got %d", len(actions))
			return
		}
		m := actions[1].Put.Item
		if actions[1].Put.ConditionExpression != "attribute_not_exists(PK)" || string(m["cloudTrashed"]) != `{"BOOL":false}` || string(m["sequence"]) != `{"N":"10"}` || wireText(m, "browsePK") != "LIBRARY#test#ACTIVE" || wireText(actions[2].Put.Item, "SK") != "CHANGE#00000000000000000010" || !strings.HasSuffix(wireText(actions[54].Put.Item, "SK"), "#T49") {
			t.Errorf("unexpected transaction %+v", actions)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == "HEAD" {
			return
		}
		if strings.HasSuffix(r.URL.Path, "/configuration/thumbnails.json") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, "<Error><Code>NoSuchKey</Code></Error>")
			return
		}
		if r.Method == "GET" {
			reads++
			_, _ = fmt.Fprint(w, "synthetic media")
			return
		}
		g.serve(t, w, r)
	}))
	defer server.Close()
	cfg := aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}
	ddb := dynamodb.NewFromConfig(cfg, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(server.URL) })
	sc := s3.NewFromConfig(cfg, func(o *s3.Options) { o.BaseEndpoint = aws.String(server.URL); o.UsePathStyle = true })
	cloud := &AWSCloud{ddb: ddb, s3: sc, bucket: "synthetic", table: "gallery", library: "test"}
	opts := Options{Workspace: t.TempDir(), CatalogVersion: 2, Region: cfg.Region, Library: "test", Bucket: cloud.bucket, Table: cloud.table}
	app, err := Open(t.Context(), opts, cloud)
	if err != nil {
		t.Fatal(err)
	}
	i := readySource(t, app)
	tags := make([]string, 50)
	for n := range tags {
		tags[n] = fmt.Sprintf("tag%d", n)
	}
	if err = app.Edit([]string{i.ID}, "Sea", tags); err != nil {
		t.Fatal(err)
	}
	if err = app.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, app)
	// The synthetic source is not decodable. Keep the original and flag its previews.
	mu.Lock()
	sequence := g.sequence
	g.rows["CONTROL"]["catalogId"] = wireString("replacement")
	mu.Unlock()
	if app.jobState().Warnings != 1 || app.jobState().Error != "" || !onlyItem(t, app).Migrated || sequence != 10 {
		t.Fatalf("migration failed: %+v %+v", app.jobState(), onlyItem(t, app))
	}
	if err = app.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, app)
	mu.Lock()
	blocked := reads == 1 && g.sequence == 10
	mu.Unlock()
	if !strings.Contains(app.jobState().Error, "identity") || !blocked {
		t.Fatalf("replacement not blocked: %+v", app.jobState())
	}
	if err = app.Close(); err != nil {
		t.Fatal(err)
	}
	saved, _, err := WorkspaceDestination(opts.Workspace)
	if err != nil || saved.CatalogVersion != 2 {
		t.Fatalf("lost version: %+v %v", saved, err)
	}
	opts.CatalogVersion = 1
	if err = CheckWorkspaceDestination(opts); err == nil {
		t.Fatal("allowed downgrade")
	}
}

func TestGalleryEditPreservesCloudFields(t *testing.T) {
	id := strings.Repeat("a", 64)
	g := newGalleryTable(4)
	row := wireKey("MEDIA#" + id)
	row["revision"] = wireString("r4")
	row["cloudTrashed"] = json.RawMessage(`{"BOOL":true}`)
	row["dateOrigin"] = wireString("manual")
	row["future"] = wireString("keep")
	row["data"] = wireString(fmt.Sprintf(`{"id":"%s","revision":"r4","date":"0001-01-01T00:00:00Z","tags":["a","b"],"future":{"n":9007199254740993}}`, id))
	g.rows["MEDIA#"+id] = row
	g.published = func(actions []galleryTransactionItem) {
		if len(actions) != 6 {
			t.Error("wrong action count")
			return
		}
		m := actions[1].Put.Item
		if !strings.HasSuffix(wireText(m, "browsePK"), "#TRASH") || !strings.Contains(wireText(m, "data"), "9007199254740993") || wireText(m, "future") != "keep" || wireText(m, "dateOrigin") != "manual" || string(m["cloudTrashed"]) != `{"BOOL":true}` || wireText(actions[1].Put.ExpressionAttributeValues, ":rev") != "r4" {
			t.Errorf("lost gallery fields %s", m)
		}
		if !strings.Contains(wireText(actions[3].Put.Item, "browsePK"), "#TRASH#TAG#") || actions[4].Delete == nil {
			t.Error("stale facets")
		}
	}
	c := g.client(t)
	a := Asset{ID: id, Revision: "r5", Title: "edited", Tags: []string{"new"}}
	if err := c.Save(t.Context(), a, "stale"); err == nil {
		t.Fatal("accepted stale revision")
	}
	if err := c.Save(t.Context(), a, "r4"); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sequence != 5 || g.owner(id) != "" {
		t.Fatal("unexpected write count")
	}
}
