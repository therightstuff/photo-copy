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
	"github.com/aws/aws-sdk-go-v2/service/backup"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
)

func TestSnapshotRequests(t *testing.T) {
	const table = "arn:aws:dynamodb:us-east-1:123456789012:table/catalog"
	const role = "arn:aws:iam::123456789012:role/backup"
	const host = "127.0.0.1:8787"
	var manual, plans, assignments atomic.Int32
	var advanced, changed atomic.Bool
	var plan atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("X-Amz-Target") {
		case "DynamoDB_20120810.DescribeTable":
			_, _ = fmt.Fprint(w, strings.Replace(browseDescription, `"TableStatus"`, `"TableArn":"`+table+`","TableStatus"`, 1))
			return
		case "DynamoDB_20120810.GetItem":
			id := "test-id"
			if changed.Load() {
				id = "replacement"
			}
			_, _ = fmt.Fprintf(w, `{"Item":{"PK":{"S":"LIBRARY#test"},"SK":{"S":"CONTROL"},"catalogId":{"S":"%s"},"generation":{"N":"9007199254740993"},"state":{"S":"ready"},"sequence":{"N":"127"},"schemaVersion":{"N":"2"}}}`, id)
			return
		case "DynamoDB_20120810.CreateBackup":
			var in dynamodb.CreateBackupInput
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
			}
			if aws.ToString(in.TableName) != "catalog" || aws.ToString(in.BackupName) != "before-import" {
				t.Errorf("wrong snapshot %+v", in)
			}
			manual.Add(1)
			_, _ = fmt.Fprint(w, `{"BackupDetails":{"BackupArn":"synthetic-backup","BackupStatus":"CREATING"}}`)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /account-settings":
			_, _ = fmt.Fprintf(w, `{"ResourceTypeOptInPreference":{"DynamoDB":true},"ResourceTypeManagementPreference":{"DynamoDB":%t}}`, advanced.Load())
		case "GET /backup-vaults/Default":
			_, _ = fmt.Fprint(w, `{"BackupVaultName":"Default"}`)
		case "PUT /backup/plans":
			var in backup.CreateBackupPlanInput
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
				return
			}
			if in.BackupPlan == nil || len(in.BackupPlan.Rules) != 1 || in.CreatorRequestId == nil {
				t.Errorf("missing plan %+v", in)
				return
			}
			rule := in.BackupPlan.Rules[0]
			if aws.ToString(rule.ScheduleExpression) != "cron(0 5 12 * ? *)" || aws.ToString(rule.TargetBackupVaultName) != "Default" || rule.Lifecycle == nil || aws.ToInt64(rule.Lifecycle.DeleteAfterDays) != 120 || aws.ToInt64(rule.Lifecycle.MoveToColdStorageAfterDays) != 30 {
				t.Errorf("wrong rule %+v", rule)
			}
			plans.Add(1)
			plan.Store(in.BackupPlan)
			_, _ = fmt.Fprint(w, `{"BackupPlanId":"plan"}`)
		case "GET /backup/plans/plan":
			if err := json.NewEncoder(w).Encode(map[string]any{"BackupPlan": plan.Load()}); err != nil {
				t.Error(err)
			}
		case "GET /backup/plans/plan/selections":
			if assignments.Load() > 0 {
				_, _ = fmt.Fprint(w, `{"BackupSelectionsList":[{"SelectionId":"assigned"}]}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"BackupSelectionsList":[]}`)
		case "PUT /backup/plans/plan/selections":
			var in backup.CreateBackupSelectionInput
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
				return
			}
			s := in.BackupSelection
			if s == nil || aws.ToString(s.IamRoleArn) != role || len(s.Resources) != 1 || s.Resources[0] != table {
				t.Errorf("wrong selection %+v", s)
			}
			assignments.Add(1)
			_, _ = fmt.Fprint(w, `{"SelectionId":"assigned"}`)
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	cfg := aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}, BaseEndpoint: aws.String(server.URL)}
	c := &AWSCloud{ddb: dynamodb.NewFromConfig(cfg), backups: backup.NewFromConfig(cfg), table: "catalog", library: "test"}
	a, err := Open(t.Context(), Options{Workspace: t.TempDir(), Table: "catalog", Library: "test", Prefix: "family", Bucket: "private", Region: cfg.Region, CatalogVersion: 2}, c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	}()
	a.EnableStorageSetup(nil)
	h := a.Handler(host)
	gallery := func() *httptest.ResponseRecorder { return request(h, "GET", "/api/storage/gallery", host, "", "", "") }
	w := gallery()
	var config map[string]string
	if err = json.Unmarshal(w.Body.Bytes(), &config); err != nil {
		t.Fatal(w.Body.String())
	}
	if len(config) != 6 || config["catalogId"] != "test-id" || config["generation"] != "9007199254740993" || config["prefix"] != "family" || config["bucket"] != "private" || config["library"] != "test" || config["table"] != "catalog" {
		t.Fatal(config)
	}
	post := func(body snapshotRequest, code int) {
		t.Helper()
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		w := request(h, "POST", "/api/storage/snapshot", host, "http://"+host, "", string(payload))
		if w.Code != code {
			t.Fatalf("got %d want %d: %s", w.Code, code, w.Body.String())
		}
		if code == http.StatusOK {
			var result map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"manual": "synthetic-backup", "monthly": "plan"}
			if result["identifier"] != want[body.Kind] {
				t.Fatalf("wrong copyable identifier: %v", result)
			}
		}
	}
	s := snapshotRequest{Kind: "manual", Table: "catalog", Region: cfg.Region, Name: "before-import"}
	post(s, 400)
	s.Confirmed = true
	post(s, 200)
	s = snapshotRequest{Kind: "monthly", Table: "catalog", Region: cfg.Region, Confirmed: true, Day: 12, Retain: 119, ColdAfter: 30, Vault: "Default", Role: role}
	post(s, 400)
	s.Retain = 120
	post(s, 502)
	if plans.Load() != 0 {
		t.Fatal("created plan without advanced features")
	}
	advanced.Store(true)
	post(s, 200)
	post(s, 502)
	changed.Store(true)
	post(s, 502)
	if gallery().Code != 502 || assignments.Load() != 1 || plans.Load() != 2 || manual.Load() != 1 {
		t.Fatal("unexpected side effects or unverified configuration")
	}
}
