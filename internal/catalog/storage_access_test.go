package catalog

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

func TestStorageAccess(t *testing.T) {
	const role = "arn:aws:iam::123456789012:role/team/catalog"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/xml")
		if r.FormValue("Action") == "GetRole" {
			switch r.FormValue("RoleName") {
			case "catalog":
				_, _ = io.WriteString(w, `<GetRoleResponse><GetRoleResult><Role><RoleName>catalog</RoleName><Arn>`+role+`</Arn></Role></GetRoleResult></GetRoleResponse>`)
				return
			case "AWSBackupDefaultServiceRole":
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `<ErrorResponse><Error><Code>NoSuchEntity</Code></Error></ErrorResponse>`)
				return
			}
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<ErrorResponse><Error><Code>AccessDenied</Code><Message>private-error</Message></Error></ErrorResponse>`)
	}))
	defer server.Close()
	cfg := aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}, BaseEndpoint: aws.String(server.URL)}
	a := openTest(t, nil)
	a.EnableStorageSetup(nil)
	a.cloud = &AWSCloud{roles: iam.NewFromConfig(cfg), identityClient: sts.NewFromConfig(cfg)}
	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	for _, tc := range []struct {
		path string
		code int
		want string
	}{
		{"credentials", 502, "Could not verify"},
		{"backup-role", 404, "AWSBackupDefaultServiceRole"},
		{"backup-role?name=catalog", 200, role},
		{"backup-role?name=restricted", 403, "iam:GetRole"},
		{"backup-role?name=team/catalog", 400, "without its path"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			res := request(h, "GET", "/api/storage/"+tc.path, host, "", "", "")
			body := res.Body.String()
			if res.Code != tc.code || !strings.Contains(body, tc.want) || strings.Contains(body, "private-error") {
				t.Fatalf("got %d %s", res.Code, body)
			}
		})
	}
}
