package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
)

func TestCreateCatalogRequestsOnDemandStringKeysAndWaits(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "existing table"}[failure], func(t *testing.T) {
			creates, describes := 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/x-amz-json-1.0")
				switch r.Header.Get("X-Amz-Target") {
				case "DynamoDB_20120810.CreateTable":
					creates++
					var body dynamodb.CreateTableInput
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if aws.ToString(body.TableName) != "synthetic-catalog" || body.BillingMode != "PAY_PER_REQUEST" || len(body.AttributeDefinitions) != 2 || len(body.KeySchema) != 2 {
						t.Errorf("unexpected creation: %+v", body)
					}
					for i, name := range []string{"PK", "SK"} {
						if aws.ToString(body.AttributeDefinitions[i].AttributeName) != name || body.AttributeDefinitions[i].AttributeType != "S" || aws.ToString(body.KeySchema[i].AttributeName) != name {
							t.Errorf("wrong key: %+v", body)
						}
					}
					if body.KeySchema[0].KeyType != "HASH" || body.KeySchema[1].KeyType != "RANGE" {
						t.Error("wrong key schema")
					}
					if failure {
						w.WriteHeader(400)
						_, _ = w.Write([]byte(`{"__type":"ResourceInUseException","message":"synthetic existing table"}`))
						return
					}
					_, _ = w.Write([]byte(`{}`))
				case "DynamoDB_20120810.DescribeTable":
					describes++
					_, _ = w.Write([]byte(`{"Table":{"TableStatus":"ACTIVE"}}`))
				default:
					t.Errorf("unexpected operation %s", r.Header.Get("X-Amz-Target"))
				}
			}))
			defer srv.Close()
			client := dynamodb.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(srv.URL) })
			c := &AWSCloud{ddb: client, table: "synthetic-catalog"}
			err := c.CreateCatalog(context.Background())
			if failure {
				if err == nil || !strings.Contains(err.Error(), "existing-table option") || describes != 0 {
					t.Fatalf("unexpected failure: %v (%d describes)", err, describes)
				}
			} else if err != nil || describes != 1 {
				t.Fatalf("did not wait: %v (%d describes)", err, describes)
			}
			if creates != 1 {
				t.Fatalf("creation was retried %d times", creates)
			}
		})
	}
}

func TestCreateGalleryCatalog(t *testing.T) {
	var initialized bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		switch r.Header.Get("X-Amz-Target") {
		case "DynamoDB_20120810.CreateTable":
			var body dynamodb.CreateTableInput
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			if !aws.ToBool(body.DeletionProtectionEnabled) || len(body.AttributeDefinitions) != 4 || len(body.GlobalSecondaryIndexes) != 1 {
				t.Errorf("invalid table: %+v", body)
				return
			}
			idx := body.GlobalSecondaryIndexes[0]
			if aws.ToString(idx.IndexName) != "Browse" || idx.Projection.ProjectionType != "KEYS_ONLY" || aws.ToString(idx.KeySchema[0].AttributeName) != "browsePK" || aws.ToString(idx.KeySchema[1].AttributeName) != "browseSK" {
				t.Errorf("invalid index: %+v", idx)
			}
		case "DynamoDB_20120810.DescribeTable":
			_, _ = w.Write([]byte(browseDescription))
			return
		case "DynamoDB_20120810.PutItem":
			var body struct {
				ConditionExpression string
				Item                map[string]map[string]string
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			m := body.Item
			initialized = body.ConditionExpression == "attribute_not_exists(PK)" && m["PK"]["S"] == "LIBRARY#test" && m["SK"]["S"] == "CONTROL" && m["sequence"]["N"] == "0" && m["schemaVersion"]["N"] == "2" && m["catalogId"]["S"] != "" && m["state"]["S"] == "ready"
		default:
			t.Error("unexpected request")
		}
		_, _ = w.Write([]byte("{}"))
	}))
	c := &AWSCloud{version: 2, table: "gallery", library: "test", ddb: dynamodb.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(srv.URL) })}
	err := c.CreateCatalog(t.Context())
	srv.Close()
	if err != nil || !initialized {
		t.Fatalf("missing v2 control record: %v", err)
	}
}
