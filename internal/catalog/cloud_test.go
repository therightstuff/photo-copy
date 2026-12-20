package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestAWSUploadVerifiesRemoteContentAndDoesNotOverwrite(t *testing.T) {
	var uploaded []byte
	var puts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "HEAD":
			if uploaded == nil {
				w.WriteHeader(403)
				return
			}
			w.Header().Set("Content-Length", "15")
		case "PUT":
			puts.Add(1)
			if r.Header.Get("If-None-Match") != "*" || r.Header.Get("X-Amz-Storage-Class") != "STANDARD" {
				t.Error("missing conditional creation or storage class")
			}
			b, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			uploaded = b
			w.Header().Set("ETag", `"synthetic"`)
		case "GET":
			_, _ = w.Write(uploaded)
		default:
			t.Errorf("unexpected request: %s", r.Method)
		}
	}))
	defer srv.Close()
	sc := s3.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}, func(o *s3.Options) { o.BaseEndpoint = aws.String(srv.URL); o.UsePathStyle = true })
	c := &AWSCloud{s3: sc, upload: transfermanager.New(sc), bucket: "synthetic"}
	data := []byte("synthetic media")
	id, n, err := hashReader(context.Background(), strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "photo.png")
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	a := Asset{ID: id, Size: n, Name: "photo.png", Key: "media/" + id}
	if err = c.Ensure(context.Background(), a, f); err != nil {
		t.Fatal(err)
	}
	if err = c.Ensure(context.Background(), a, nil); err != nil {
		t.Fatal(err)
	}
	if puts.Load() != 1 {
		t.Fatal("re-uploaded existing object")
	}
	uploaded = []byte("corrupt bytes")
	if err = c.Ensure(context.Background(), a, f); err == nil {
		t.Fatal("accepted corrupted remote content")
	}
	if puts.Load() != 1 {
		t.Fatal("overwrote mismatching remote object")
	}
}

func TestAWSDynamoPaginationAndConditionalSave(t *testing.T) {
	var pages atomic.Int32
	asset := Asset{ID: strings.Repeat("a", 64), Name: "synthetic.png", Key: "media/hash", Revision: "revision"}
	payload, _ := json.Marshal(asset)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		switch r.Header.Get("X-Amz-Target") {
		case "DynamoDB_20120810.Query":
			if string(body["ConsistentRead"]) != "true" {
				t.Error("query was not strongly consistent")
			}
			page := pages.Add(1)
			if page == 1 {
				_, _ = io.WriteString(w, `{"Items":[],"LastEvaluatedKey":{"PK":{"S":"LIBRARY#test"},"SK":{"S":"MEDIA#cursor"}}}`)
				return
			}
			if len(body["ExclusiveStartKey"]) == 0 {
				t.Error("lost query cursor")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{map[string]any{"data": map[string]string{"S": string(payload)}, "PK": map[string]string{"S": "LIBRARY#test"}, "SK": map[string]string{"S": "MEDIA#" + asset.ID}, "revision": map[string]string{"S": asset.Revision}}}})
		case "DynamoDB_20120810.PutItem":
			var condition string
			_ = json.Unmarshal(body["ConditionExpression"], &condition)
			if condition != "#r = :expected AND attribute_not_exists(cloudTrashed) AND attribute_not_exists(browsePK)" {
				t.Errorf("missing revision condition: %s", condition)
			}
			if !strings.Contains(string(body["ExpressionAttributeValues"]), "previous") {
				t.Error("lost expected revision")
			}
			_, _ = io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected operation %s", r.Header.Get("X-Amz-Target"))
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	dc := dynamodb.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(srv.URL) })
	c := &AWSCloud{ddb: dc, table: "synthetic", library: "test"}
	var found []Asset
	if err := c.List(context.Background(), func(a Asset) error { found = append(found, a); return nil }); err != nil {
		t.Fatal(err)
	}
	if pages.Load() != 2 || len(found) != 1 || found[0].ID != asset.ID {
		t.Fatal("pagination dropped an empty page or media")
	}
	if err := c.Save(context.Background(), asset, "previous"); err != nil {
		t.Fatal(err)
	}
}

func TestAWSValidateCatalogRejectsWrongKeySchema(t *testing.T) {
	for _, scalar := range []string{"S", "N"} {
		t.Run(scalar, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Amz-Target") != "DynamoDB_20120810.DescribeTable" {
					t.Error("unexpected metadata operation")
				}
				w.Header().Set("Content-Type", "application/x-amz-json-1.0")
				_, _ = fmt.Fprintf(w, `{"Table":{"TableStatus":"ACTIVE","KeySchema":[{"AttributeName":"PK","KeyType":"HASH"},{"AttributeName":"SK","KeyType":"RANGE"}],"AttributeDefinitions":[{"AttributeName":"PK","AttributeType":"%s"},{"AttributeName":"SK","AttributeType":"S"}]}}`, scalar)
			}))
			defer server.Close()
			client := dynamodb.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(server.URL) })
			c := &AWSCloud{ddb: client, table: "synthetic"}
			err := c.ValidateCatalog(context.Background())
			if (err == nil) != (scalar == "S") {
				t.Fatalf("schema validation returned %v for PK type %s", err, scalar)
			}
		})
	}
}

func TestMigrationRefreshesCredentialsAtPreflight(t *testing.T) {
	var calls atomic.Int32
	cache := aws.NewCredentialsCache(aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		key := "stale"
		if calls.Add(1) > 1 {
			key = "renewed"
		}
		return aws.Credentials{AccessKeyID: key, SecretAccessKey: "synthetic"}, nil
	}))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), "Credential=stale/") {
			w.Header().Set("Content-Type", "application/x-amz-json-1.0")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"__type":"ExpiredTokenException","message":"expired"}`)
			return
		}
		switch r.Method {
		case "POST":
			_, _ = io.WriteString(w, "{}")
		case "HEAD":
			w.Header().Set("Content-Length", "15")
		case "GET":
			_, _ = io.WriteString(w, "synthetic media")
		default:
			t.Errorf("unexpected request %s", r.Method)
		}
	}))
	defer srv.Close()
	cfg := aws.Config{Region: "us-east-1", Credentials: cache, BaseEndpoint: aws.String(srv.URL), Retryer: func() aws.Retryer { return aws.NopRetryer{} }}
	app := openTest(t, nil)
	item := source(t, app)
	app.cloud = &AWSCloud{credentials: cache, version: 1, table: "catalog", bucket: "synthetic", ddb: dynamodb.NewFromConfig(cfg), s3: s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })}
	ready := make(chan struct{}, 2)
	app.onMigrationWarning = func() { ready <- struct{}{} }
	if err := app.Migrate([]string{item.ID}); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	go func() { app.wg.Wait(); close(finished) }()
	select {
	case <-ready:
	case <-finished:
		t.Fatalf("expected preflight warning: %+v", app.jobState())
	}
	j := app.jobState()
	if j.MigratingID != "" || j.MigrationWarning == nil || j.MigrationWarning.Reason != "credentials" {
		t.Fatalf("unexpected preflight state: %+v", j)
	}
	catalogRequest(t, app, "migrations/control", map[string]string{"job": j.ID, "warning": j.MigrationWarning.ID, "action": "retry"}, 202, nil)
	select {
	case <-ready:
		t.Fatal("credentials still stale")
	case <-finished:
	}
	if job := app.jobState(); job.Error != "" || job.Done != 1 || calls.Load() != 2 || !onlyItem(t, app).Migrated {
		t.Fatalf("retry failed: %+v", job)
	}
}
