package catalog

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

func TestCreateBackupRoleSafeguards(t *testing.T) {
	const host = "127.0.0.1:8787"
	const confirmed = `{"account":"123456789012","confirmed":true}`
	const role = `<Role><RoleId>created</RoleId><Arn>arn:aws:iam::123456789012:role/service-role/AWSBackupDefaultServiceRole</Arn></Role>`
	for _, tc := range []struct {
		name, body, lookup string
		code, writes       int
		want               string
	}{
		{"cancelled", `{"account":"123456789012"}`, "", 400, 0, "confirm"},
		{"account changed", `{"account":"111111111111","confirmed":true}`, "", 409, 0, "account"},
		{"exists", confirmed, "existing", 409, 0, "already exists"},
		{"denied", confirmed, "denied", 502, 0, "iam:GetRole"},
		{"create race", confirmed, "race", 502, 1, "not confirmed"},
		{"incomplete", confirmed, "missing", 502, 2, "finish both policy attachments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/xml")
				switch r.FormValue("Action") {
				case "GetCallerIdentity":
					_, _ = io.WriteString(w, `<GetCallerIdentityResponse><GetCallerIdentityResult><Arn>arn:aws:iam::123456789012:user/test</Arn><Account>123456789012</Account></GetCallerIdentityResult></GetCallerIdentityResponse>`)
					return
				case "GetRole":
					if tc.lookup == "existing" || writes.Load() > 0 {
						_, _ = io.WriteString(w, `<GetRoleResponse><GetRoleResult>`+role+`</GetRoleResult></GetRoleResponse>`)
						return
					}
					if tc.lookup != "denied" {
						w.WriteHeader(404)
						_, _ = io.WriteString(w, `<ErrorResponse><Error><Code>NoSuchEntity</Code></Error></ErrorResponse>`)
						return
					}
				case "CreateRole":
					writes.Add(1)
					if tc.lookup == "race" {
						w.WriteHeader(409)
						_, _ = io.WriteString(w, `<ErrorResponse><Error><Code>EntityAlreadyExists</Code></Error></ErrorResponse>`)
						return
					}
					_, _ = io.WriteString(w, `<CreateRoleResponse><CreateRoleResult>`+role+`</CreateRoleResult></CreateRoleResponse>`)
					return
				case "AttachRolePolicy":
					writes.Add(1)
				default:
					t.Errorf("unexpected IAM operation %s", r.FormValue("Action"))
				}
				w.WriteHeader(403)
				_, _ = io.WriteString(w, `<ErrorResponse><Error><Code>AccessDenied</Code></Error></ErrorResponse>`)
			}))
			defer server.Close()
			cfg := aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}, BaseEndpoint: aws.String(server.URL)}
			a := openTest(t, nil)
			a.EnableStorageSetup(nil)
			a.opts.Table = "catalog"
			a.cloud = &AWSCloud{roles: iam.NewFromConfig(cfg), identityClient: sts.NewFromConfig(cfg)}
			w := request(a.Handler(host), "POST", "/api/storage/backup-role", host, "http://"+host, "", tc.body)
			if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.want) || int(writes.Load()) != tc.writes {
				t.Fatalf("got %d %s, %d writes", w.Code, w.Body.String(), writes.Load())
			}
		})
	}
}
