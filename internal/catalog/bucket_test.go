package catalog

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type bucketFixture struct {
	lifecycle string
	exists    bool
	region    string
	fail      string
	puts      []string
	creates   int
	bucket    string
	public    bool
}

func bucketServer(t *testing.T, f *bucketFixture) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Authorization"), "DEFAULTTEST") {
			t.Error("did not use explicit default profile")
		}
		body, _ := io.ReadAll(r.Body)
		if r.Method == "POST" && strings.Contains(string(body), "Action=GetCallerIdentity") {
			w.Header().Set("Content-Type", "text/xml")
			_, _ = io.WriteString(w, `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult><Arn>arn:aws:iam::123456789012:user/synthetic</Arn><UserId>synthetic</UserId><Account>123456789012</Account></GetCallerIdentityResult></GetCallerIdentityResponse>`)
			return
		}
		if r.Method == "HEAD" {
			if !f.exists {
				w.WriteHeader(404)
				return
			}
			w.Header().Set("x-amz-bucket-region", f.region)
			return
		}
		operation := ""
		for key := range r.URL.Query() {
			if key != "x-id" {
				operation = key
			}
		}
		if r.Method == "PUT" {
			f.puts = append(f.puts, operation)
			if operation == "" {
				f.creates++
				f.bucket = strings.TrimPrefix(r.URL.Path, "/")
				if r.Header.Get("x-amz-object-ownership") != "BucketOwnerEnforced" {
					t.Error("ACLs not disabled at creation")
				}
				if f.region == "us-east-1" && strings.Contains(string(body), "LocationConstraint") {
					t.Error("us-east-1 must omit location constraint")
				}
				if f.region != "us-east-1" && !strings.Contains(string(body), f.region) {
					t.Error("missing regional location constraint")
				}
			} else if r.Header.Get("x-amz-expected-bucket-owner") != "123456789012" {
				t.Error("missing owner guard")
			}
			if operation == f.fail {
				if operation == "" {
					w.WriteHeader(503)
					_, _ = io.WriteString(w, `<Error><Code>ServiceUnavailable</Code><Message>synthetic failure</Message></Error>`)
				} else {
					w.WriteHeader(403)
					_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>synthetic failure</Message></Error>`)
				}
				return
			}
			if operation == "" {
				f.exists = true
			}
			if operation == "policy" {
				for _, required := range []string{`"Effect":"Deny"`, `"Action":"s3:*"`, `"aws:SecureTransport":"false"`, `"aws:PrincipalIsAWSService":"false"`, "arn:aws:s3:::" + f.bucket + "/*"} {
					if !strings.Contains(string(body), required) {
						t.Error("missing security policy component", required)
					}
				}
			}
			if operation == "lifecycle" && (strings.Contains(string(body), "<Expiration>") || !strings.Contains(string(body), "<DaysAfterInitiation>7</DaysAfterInitiation>")) {
				t.Error("unsafe lifecycle rules")
			}
			if operation == "versioning" && !strings.Contains(string(body), "<Status>Enabled</Status>") {
				t.Error("versioning disabled")
			}
			if operation == "encryption" && !strings.Contains(string(body), "AES256") {
				t.Error("wrong encryption")
			}
			if operation == "publicAccessBlock" {
				for _, flag := range []string{"BlockPublicAcls", "IgnorePublicAcls", "BlockPublicPolicy", "RestrictPublicBuckets"} {
					if !strings.Contains(string(body), "<"+flag+">true</"+flag+">") {
						t.Error("missing public access protection", flag)
					}
				}
			}
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		switch operation {
		case "publicAccessBlock":
			_, _ = fmt.Fprintf(w, `<PublicAccessBlockConfiguration><BlockPublicAcls>%t</BlockPublicAcls><IgnorePublicAcls>true</IgnorePublicAcls><BlockPublicPolicy>true</BlockPublicPolicy><RestrictPublicBuckets>true</RestrictPublicBuckets></PublicAccessBlockConfiguration>`, !f.public)
		case "ownershipControls":
			_, _ = io.WriteString(w, `<OwnershipControls><Rule><ObjectOwnership>BucketOwnerEnforced</ObjectOwnership></Rule></OwnershipControls>`)
		case "encryption":
			_, _ = io.WriteString(w, `<ServerSideEncryptionConfiguration><Rule><ApplyServerSideEncryptionByDefault><SSEAlgorithm>AES256</SSEAlgorithm></ApplyServerSideEncryptionByDefault></Rule></ServerSideEncryptionConfiguration>`)
		case "versioning":
			_, _ = io.WriteString(w, `<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`)
		case "lifecycle":
			if f.lifecycle != "" {
				_, _ = io.WriteString(w, f.lifecycle)
				return
			}
			_, _ = io.WriteString(w, `<LifecycleConfiguration><Rule><ID>cleanup</ID><Status>Enabled</Status><Filter/><AbortIncompleteMultipartUpload><DaysAfterInitiation>7</DaysAfterInitiation></AbortIncompleteMultipartUpload></Rule></LifecycleConfiguration>`)
		case "policy":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"Statement":[{"Effect":"Deny","Principal":"*","Action":"s3:*","Resource":["arn:aws:s3:::%s","arn:aws:s3:::%s/*"],"Condition":{"Bool":{"aws:SecureTransport":"false","aws:PrincipalIsAWSService":"false"}}}]}`, f.bucket, f.bucket)
		default:
			t.Errorf("unexpected S3 request %s %s", r.Method, r.URL)
			w.WriteHeader(400)
		}
	}))
}

func defaultProfileFixture(t *testing.T, url string) {
	t.Helper()
	dir := t.TempDir()
	credentials := filepath.Join(dir, "credentials")
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(credentials, []byte("[default]\naws_access_key_id=DEFAULTTEST\naws_secret_access_key=synthetic-default-secret\n[wrong]\naws_access_key_id=WRONGTEST\naws_secret_access_key=synthetic-wrong-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("[default]\nregion=us-east-1\n[profile wrong]\nregion=us-west-2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"AWS_SHARED_CREDENTIALS_FILE": credentials, "AWS_CONFIG_FILE": config, "AWS_PROFILE": "wrong", "AWS_ACCESS_KEY_ID": "ENVTEST", "AWS_SECRET_ACCESS_KEY": "synthetic-env-secret", "AWS_SESSION_TOKEN": "", "AWS_ENDPOINT_URL": url, "AWS_ENDPOINT_URL_S3": url, "AWS_ENDPOINT_URL_STS": url, "AWS_EC2_METADATA_DISABLED": "true"} {
		t.Setenv(key, value)
	}
}

func TestBucketCreationDefaultProfileRegionalSettingsAndVerification(t *testing.T) {
	for _, region := range []string{"us-east-1", "us-west-2"} {
		t.Run(region, func(t *testing.T) {
			fixture := &bucketFixture{region: region, fail: "never"}
			server := bucketServer(t, fixture)
			defer server.Close()
			defaultProfileFixture(t, server.URL)
			setup, err := NewBucketSetup(context.Background(), region)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := setup.Plan(context.Background(), "photo-copy-test", true)
			if err != nil {
				t.Fatal(err)
			}
			if plan.Account != "123456789012" || !strings.HasPrefix(plan.Name, "photo-copy-test-") {
				t.Fatalf("wrong proposal: %+v", plan)
			}
			if len(fixture.puts) != 0 {
				t.Fatal("planning mutated AWS")
			}
			if err = setup.Create(context.Background(), plan); err != nil {
				t.Fatal(err)
			}
			if err = setup.Check(context.Background(), plan); err != nil {
				t.Fatal(err)
			}
			if fixture.creates != 1 || len(fixture.puts) != 6 {
				t.Fatalf("wrong configuration calls: %v", fixture.puts)
			}
		})
	}
}

func TestBucketCreationDoesNotAdoptExistingOrRetryAmbiguousCreate(t *testing.T) {
	for _, existing := range []bool{true, false} {
		t.Run(fmt.Sprint(existing), func(t *testing.T) {
			fixture := &bucketFixture{region: "us-east-1", exists: existing, fail: ""}
			server := bucketServer(t, fixture)
			defer server.Close()
			defaultProfileFixture(t, server.URL)
			setup, err := NewBucketSetup(context.Background(), fixture.region)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := setup.Plan(context.Background(), "photo-copy-test", true)
			if err != nil {
				t.Fatal(err)
			}
			if err = setup.Create(context.Background(), plan); err == nil {
				t.Fatal("expected refusal or failed create")
			}
			if existing && len(fixture.puts) != 0 {
				t.Fatal("mutated existing bucket")
			}
			if !existing && fixture.creates != 1 {
				t.Fatal("retried non-idempotent CreateBucket")
			}
		})
	}
}

func TestExistingBucketCheckRejectsPublicAccessWithoutMutations(t *testing.T) {
	fixture := &bucketFixture{region: "us-east-1", exists: true, bucket: "synthetic-existing", public: true, fail: "never"}
	server := bucketServer(t, fixture)
	defer server.Close()
	defaultProfileFixture(t, server.URL)
	setup, err := NewBucketSetup(context.Background(), fixture.region)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := setup.Plan(context.Background(), fixture.bucket, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = setup.Check(context.Background(), plan); err == nil || !strings.Contains(err.Error(), "all four") {
		t.Fatalf("unsafe bucket accepted: %v", err)
	}
	if len(fixture.puts) != 0 {
		t.Fatal("changed existing bucket settings")
	}
}

func TestHTTPSPolicyRejectsConditionalHolesAndCrossAccountSharing(t *testing.T) {
	p := BucketPlan{Name: "synthetic", Account: "123456789012", Partition: "aws"}
	policy, err := httpsBucketPolicy(p)
	if err != nil {
		t.Fatal(err)
	}
	if !hasHTTPSPolicy(policy, p) {
		t.Fatal("valid policy rejected")
	}
	unsafe := strings.Replace(policy, `"Bool":`, `"StringEquals":{"aws:SourceVpce":"restricted"},"Bool":`, 1)
	if hasHTTPSPolicy(unsafe, p) {
		t.Fatal("accepted an HTTP deny with a coverage hole")
	}
	external := strings.Replace(policy, `"Statement":[`, `"Statement":[{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::210987654321:root"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::synthetic/*"},`, 1)
	if hasHTTPSPolicy(external, p) {
		t.Fatal("accepted cross-account sharing")
	}
	owned := strings.ReplaceAll(external, "210987654321", p.Account)
	if !hasHTTPSPolicy(owned, p) {
		t.Fatal("rejected an explicit same-account principal")
	}

}

func TestBucketPartialConfigurationReportsCreatedNameAndStops(t *testing.T) {
	fixture := &bucketFixture{region: "us-east-1", fail: "encryption"}
	server := bucketServer(t, fixture)
	defer server.Close()
	defaultProfileFixture(t, server.URL)
	setup, err := NewBucketSetup(context.Background(), fixture.region)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := setup.Plan(context.Background(), "photo-copy-test", true)
	if err != nil {
		t.Fatal(err)
	}
	err = setup.Create(context.Background(), plan)
	if err == nil || !strings.Contains(err.Error(), plan.Name) || !strings.Contains(err.Error(), "not been selected") {
		t.Fatalf("incomplete recovery message: %v", err)
	}
	if fixture.creates != 1 || len(fixture.puts) != 3 {
		t.Fatalf("continued after permission failure: %v", fixture.puts)
	}
}

func TestExistingBucketCleanupMustCoverAllObjects(t *testing.T) {
	for _, scope := range []struct {
		xml   string
		valid bool
	}{{"<Filter/>", true}, {"<Prefix/>", true}, {"<Prefix>other/</Prefix>", false}, {"<Filter><Prefix>other/</Prefix></Filter>", false}} {
		t.Run(scope.xml, func(t *testing.T) {
			fixture := &bucketFixture{region: "us-east-1", exists: true, bucket: "synthetic-existing", fail: "never", lifecycle: "<LifecycleConfiguration><Rule><ID>cleanup</ID><Status>Enabled</Status>" + scope.xml + "<AbortIncompleteMultipartUpload><DaysAfterInitiation>7</DaysAfterInitiation></AbortIncompleteMultipartUpload></Rule></LifecycleConfiguration>"}
			server := bucketServer(t, fixture)
			defer server.Close()
			defaultProfileFixture(t, server.URL)
			setup, err := NewBucketSetup(context.Background(), fixture.region)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := setup.Plan(context.Background(), fixture.bucket, false)
			if err != nil {
				t.Fatal(err)
			}
			err = setup.Check(context.Background(), plan)
			if (err == nil) != scope.valid {
				t.Fatalf("cleanup scope accepted=%t, want %t: %v", err == nil, scope.valid, err)
			}
		})
	}
}
