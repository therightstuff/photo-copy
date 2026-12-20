package catalog

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const browseDescription = `{"Table":{"TableStatus":"ACTIVE","KeySchema":[{"AttributeName":"PK","KeyType":"HASH"},{"AttributeName":"SK","KeyType":"RANGE"}],"AttributeDefinitions":[{"AttributeName":"PK","AttributeType":"S"},{"AttributeName":"SK","AttributeType":"S"},{"AttributeName":"browsePK","AttributeType":"S"},{"AttributeName":"browseSK","AttributeType":"S"}],"GlobalSecondaryIndexes":[{"IndexName":"Browse","IndexStatus":"ACTIVE","Projection":{"ProjectionType":"KEYS_ONLY"},"KeySchema":[{"AttributeName":"browsePK","KeyType":"HASH"},{"AttributeName":"browseSK","KeyType":"RANGE"}]}]}}`

func TestGalleryMigration(t *testing.T) {
	var writes, reads atomic.Int32
	var changed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "HEAD" {
			return
		}
		if strings.HasSuffix(r.URL.Path, "/configuration/thumbnails.json") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, "<Error><Code>NoSuchKey</Code></Error>")
			return
		}
		if r.Method == "GET" {
			reads.Add(1)
			_, _ = fmt.Fprint(w, "synthetic media")
			return
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		switch r.Header.Get("X-Amz-Target") {
		case "DynamoDB_20120810.DescribeTable":
			_, _ = fmt.Fprint(w, browseDescription)
		case "DynamoDB_20120810.GetItem":
			var body struct{ Key map[string]map[string]string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body.Key["SK"]["S"] != "CONTROL" {
				_, _ = fmt.Fprint(w, "{}")
				return
			}
			id := "original"
			if changed.Load() {
				id = "replacement"
			}
			_, _ = fmt.Fprintf(w, `{"Item":{"PK":{"S":"LIBRARY#test"},"SK":{"S":"CONTROL"},"schemaVersion":{"N":"2"},"generation":{"N":"1"},"state":{"S":"ready"},"catalogId":{"S":"%s"},"sequence":{"N":"9"}}}`, id)
		case "DynamoDB_20120810.TransactWriteItems":
			writes.Add(1)
			var body struct {
				TransactItems []struct {
					Update struct{ ConditionExpression string }
					Put    struct {
						Item                map[string]json.RawMessage
						ConditionExpression string
					}
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			actions := body.TransactItems
			if len(actions) != 55 {
				t.Errorf("expected 55 actions, got %d", len(actions))
				return
			}
			for _, key := range []string{"catalogId", "generation", "schemaVersion", "#state", "#seq"} {
				if !strings.Contains(actions[0].Update.ConditionExpression, key) {
					t.Errorf("missing %s condition", key)
				}
			}
			m := actions[1].Put.Item
			if actions[1].Put.ConditionExpression != "attribute_not_exists(PK)" || string(m["cloudTrashed"]) != `{"BOOL":false}` || string(m["sequence"]) != `{"N":"10"}` || string(m["browsePK"]) != `{"S":"LIBRARY#test#ACTIVE"}` || string(actions[2].Put.Item["SK"]) != `{"S":"CHANGE#00000000000000000010"}` || !strings.Contains(string(actions[54].Put.Item["SK"]), "#T49") {
				t.Errorf("unexpected transaction %+v", actions)
			}
			_, _ = fmt.Fprint(w, "{}")
		default:
			t.Errorf("unexpected operation %s", r.Header.Get("X-Amz-Target"))
		}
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
	if app.jobState().Warnings != 1 || app.jobState().Error != "" || !onlyItem(t, app).Migrated || writes.Load() != 1 {
		t.Fatalf("migration failed: %+v %+v", app.jobState(), onlyItem(t, app))
	}
	changed.Store(true)
	if err = app.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, app)
	if !strings.Contains(app.jobState().Error, "identity") || reads.Load() != 1 || writes.Load() != 1 {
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
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		switch r.Header.Get("X-Amz-Target") {
		case "DynamoDB_20120810.GetItem":
			var body struct{ Key map[string]map[string]string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body.Key["SK"]["S"] == "CONTROL" {
				_, _ = fmt.Fprint(w, `{"Item":{"PK":{"S":"LIBRARY#test"},"SK":{"S":"CONTROL"},"schemaVersion":{"N":"2"},"generation":{"N":"1"},"state":{"S":"ready"},"catalogId":{"S":"id"},"sequence":{"N":"4"}}}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"Item":{"PK":{"S":"LIBRARY#test"},"SK":{"S":"MEDIA#%s"},"revision":{"S":"r4"},"cloudTrashed":{"BOOL":true},"dateOrigin":{"S":"manual"},"future":{"S":"keep"},"data":{"S":"{\"id\":\"%s\",\"revision\":\"r4\",\"date\":\"0001-01-01T00:00:00Z\",\"tags\":[\"a\",\"b\"],\"future\":{\"n\":9007199254740993}}"}}}`, id, id)
		case "DynamoDB_20120810.TransactWriteItems":
			writes.Add(1)
			var body struct{ TransactItems []json.RawMessage }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if len(body.TransactItems) != 5 {
				t.Errorf("wrong action count")
				return
			}
			for _, want := range []string{"#TRASH", "9007199254740993", "keep", "manual", `"BOOL":true`, `"S":"r4"`} {
				if !strings.Contains(string(body.TransactItems[1]), want) {
					t.Errorf("lost %s", want)
				}
			}
			if !strings.Contains(string(body.TransactItems[3]), "#TRASH#TAG#") || !strings.Contains(string(body.TransactItems[4]), "Delete") {
				t.Error("stale facets")
			}
			_, _ = fmt.Fprint(w, "{}")
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	c := &AWSCloud{version: 2, table: "gallery", library: "test", ddb: dynamodb.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(server.URL) })}
	a := Asset{ID: id, Revision: "r5", Title: "edited", Tags: []string{"new"}}
	if err := c.Save(t.Context(), a, "stale"); err == nil {
		t.Fatal("accepted stale revision")
	}
	if err := c.Save(t.Context(), a, "r4"); err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 1 {
		t.Fatal("unexpected write count")
	}
}
