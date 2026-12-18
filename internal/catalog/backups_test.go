package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
)

func TestBackupStorageFlow(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		create                       bool
		requested, existing, updates int32
		fail                         bool
	}{
		{"new", true, 35, 0, 1, false},
		{"existing", false, 1, 0, 1, false},
		{"preserve", false, 35, 7, 0, false},
		{"opt out", true, 0, 0, 0, false},
		{"verification failed", true, 14, 0, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version := 2
			if tc.create {
				version = 1
			}
			var days, updates, checks, creates atomic.Int32
			days.Store(tc.existing)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/x-amz-json-1.0")
				var body struct {
					TableName                        string
					PointInTimeRecoverySpecification struct {
						PointInTimeRecoveryEnabled bool
						RecoveryPeriodInDays       int32
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if body.TableName != "catalog" {
					t.Errorf("unexpected table %s", body.TableName)
				}
				switch r.Header.Get("X-Amz-Target") {
				case "DynamoDB_20120810.CreateTable":
					creates.Add(1)
				case "DynamoDB_20120810.DescribeTable":
					if version == 2 {
						_, _ = fmt.Fprint(w, browseDescription)
						return
					}
					_, _ = fmt.Fprint(w, `{"Table":{"TableStatus":"ACTIVE","KeySchema":[{"AttributeName":"PK","KeyType":"HASH"},{"AttributeName":"SK","KeyType":"RANGE"}],"AttributeDefinitions":[{"AttributeName":"PK","AttributeType":"S"},{"AttributeName":"SK","AttributeType":"S"}]}}`)
					return
				case "DynamoDB_20120810.GetItem":
					if version == 2 {
						_, _ = fmt.Fprint(w, `{"Item":{"PK":{"S":"LIBRARY#test"},"SK":{"S":"CONTROL"},"catalogId":{"S":"original"},"generation":{"N":"1"},"state":{"S":"ready"},"sequence":{"N":"127"},"schemaVersion":{"N":"2"}}}`)
						return
					}
				case "DynamoDB_20120810.DescribeContinuousBackups":
					checks.Add(1)
					state := "DISABLED"
					if days.Load() > 0 {
						state = "ENABLED"
					}
					_, _ = fmt.Fprintf(w, `{"ContinuousBackupsDescription":{"ContinuousBackupsStatus":"ENABLED","PointInTimeRecoveryDescription":{"PointInTimeRecoveryStatus":"%s","RecoveryPeriodInDays":%d}}}`, state, days.Load())
					return
				case "DynamoDB_20120810.UpdateContinuousBackups":
					updates.Add(1)
					spec := body.PointInTimeRecoverySpecification
					wantDays := tc.requested
					if wantDays == 0 {
						wantDays = 7 // Enabled separately after connecting.
					}
					if !spec.PointInTimeRecoveryEnabled || spec.RecoveryPeriodInDays != wantDays || checks.Load() == 0 || tc.create && creates.Load() != 1 {
						t.Errorf("unexpected backup update: %+v", spec)
					}
					if !tc.fail {
						days.Store(spec.RecoveryPeriodInDays)
					}
				default:
					t.Errorf("unexpected operation %s", r.Header.Get("X-Amz-Target"))
				}
				_, _ = fmt.Fprint(w, "{}")
			}))
			defer srv.Close()
			cloud := &AWSCloud{table: "catalog", library: "test", version: version, ddb: dynamodb.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(srv.URL) })}
			a := openTest(t, nil)
			a.storage = &StorageManager{app: a, factory: func(context.Context, string) (BucketProvisioner, error) { return &fakeBucketSetup{}, nil }, cloud: func(context.Context, Options) (Cloud, error) { return cloud, nil }, save: func(Options, string) error { return nil }}
			plan, err := a.storage.Review(t.Context(), StorageRequest{CreateTable: tc.create, CatalogVersion: version, Table: "catalog", Region: "us-east-1", Name: "synthetic", BackupDays: tc.requested})
			if err != nil {
				t.Fatal(err)
			}
			if checks.Load() != 0 || updates.Load() != 0 || creates.Load() != 0 || plan["backupDays"] != tc.requested {
				t.Fatal("review changed AWS or lost the selection")
			}
			if err = a.storage.Apply(plan["id"].(string)); err != nil {
				t.Fatal(err)
			}
			waitJob(t, a)
			if updates.Load() != tc.updates || tc.requested == 0 && checks.Load() != 0 || tc.updates == 1 && checks.Load() != 2 {
				t.Fatalf("checks=%d updates=%d error=%s", checks.Load(), updates.Load(), a.jobState().Error)
			}
			if tc.fail {
				if a.cloudClient() != nil || !strings.Contains(a.jobState().Error, "existing-table") {
					t.Fatalf("missing recovery advice: %+v", a.jobState())
				}
				return
			}
			if a.cloudClient() == nil || a.jobState().Error != "" {
				t.Fatalf("setup failed: %+v", a.jobState())
			}
			if tc.name != "opt out" {
				return
			}
			host := "127.0.0.1:8787"
			handler := a.Handler(host)
			post := func(body string) *httptest.ResponseRecorder {
				return request(handler, "POST", "/api/storage/backups", host, "http://"+host, "", body)
			}
			for _, body := range []string{
				`{"table":"catalog","region":"us-east-1","days":35}`,
				`{"confirmed":true,"table":"other","region":"us-east-1","days":35}`,
				`{"confirmed":true,"table":"catalog","region":"us-east-1","days":36}`,
			} {
				if w := post(body); w.Code != 400 {
					t.Fatal(w.Code, w.Body.String())
				}
			}
			if updates.Load() != 0 {
				t.Fatal("unauthorized update")
			}
			for _, days := range []int{7, 35} {
				w := post(fmt.Sprintf(`{"confirmed":true,"table":"catalog","region":"us-east-1","days":%d}`, days))
				if w.Code != 200 || !strings.Contains(w.Body.String(), `"days":7`) || updates.Load() != 1 {
					t.Fatal(w.Code, w.Body.String())
				}
			}
		})
	}
}
