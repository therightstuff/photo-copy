package catalog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	st "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// StorageAccessNotice explains access and migration limits before setup.
const StorageAccessNotice = "The bucket and table stay in your AWS account. Other apps can read or write them with the right IAM permissions. Photo Copy has no bulk export or transfer to another destination. Use AWS tools to migrate both media and metadata. External changes can leave the catalog out of sync."

// BucketRequirements is shared by terminal setup, the web UI and validation errors.
var BucketRequirements = []string{
	"Dedicated general-purpose S3 bucket in the selected region and your default profile's AWS account.",
	"All four Block Public Access settings enabled; bucket policy has no public or cross-account Allow grants.",
	"Object Ownership: Bucket owner enforced (ACLs disabled).",
	"Default encryption: SSE-S3 (AES-256).",
	"Versioning enabled; retained versions incur storage charges.",
	"Use HTTPS for every S3 action on this bucket and its objects. Signed requests over plain HTTP fail even with valid permissions. Update any scripts using HTTP.",
	"The proposed policy grants no access. It exempts direct AWS service calls from this denial, but calls using your IAM role still require HTTPS.",
	"Anonymous requests lack the service identity key and fall outside this denial. Keep Block Public Access enabled.",
	"Bucket-wide lifecycle aborts incomplete multipart uploads after 7 days; no enabled expiration or storage-class transition rules anywhere in this dedicated bucket.",
	"Media remains readable in STANDARD storage; no Glacier/Deep Archive transitions for the app prefix.",
}

// BucketPlan is a read-only proposal; no resource is created until explicitly applied.
type BucketPlan struct {
	Name      string `json:"name"`
	Region    string `json:"region"`
	Account   string `json:"account"`
	Partition string `json:"-"`
}

// BucketProvisioner separates the reviewed plan from its cloud side effects.
type BucketProvisioner interface {
	Plan(context.Context, string, bool) (BucketPlan, error)
	Create(context.Context, BucketPlan) error
	Check(context.Context, BucketPlan) error
}

// BucketFactory configures a default-profile provisioner for a region.
type BucketFactory func(context.Context, string) (BucketProvisioner, error)

type bucketSetup struct {
	client   *s3.Client
	identity *sts.Client
	region   string
	plan     *BucketPlan
	create   bool
}

// NewBucketSetup explicitly selects the host's default profile, even if AWS_PROFILE is set.
func NewBucketSetup(ctx context.Context, region string) (BucketProvisioner, error) {
	if region == "" {
		return nil, fmt.Errorf("AWS region is required")
	}
	cfg, err := loadAWSConfig(ctx, region, "default")
	if err != nil {
		return nil, fmt.Errorf("load AWS default profile (configure it on the host first): %w", err)
	}
	return &bucketSetup{client: s3.NewFromConfig(cfg), identity: sts.NewFromConfig(cfg), region: region}, nil
}

var bucketPrefixPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,36}[a-z0-9]$`)

func validateBucketPrefix(prefix string) error {
	if !bucketPrefixPattern.MatchString(prefix) || strings.HasPrefix(prefix, "xn--") || strings.HasPrefix(prefix, "sthree-") || strings.HasPrefix(prefix, "amzn-s3-demo-") {
		return fmt.Errorf("bucket prefix must be 3–38 lowercase letters, digits or hyphens, starting and ending with a letter or digit, without a reserved S3 prefix")
	}
	return nil
}

func (b *bucketSetup) Plan(ctx context.Context, name string, create bool) (BucketPlan, error) {
	if create {
		if err := validateBucketPrefix(name); err != nil {
			return BucketPlan{}, err
		}
		suffix := make([]byte, 12)
		if _, err := rand.Read(suffix); err != nil {
			return BucketPlan{}, err
		}
		name += "-" + hex.EncodeToString(suffix)
	} else if name == "" || strings.ContainsAny(name, "/:\\\r\n") {
		return BucketPlan{}, fmt.Errorf("enter a bucket name, without an S3 URL or prefix")
	}
	callCtx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	identity, err := b.identity.GetCallerIdentity(callCtx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return BucketPlan{}, fmt.Errorf("identify the AWS default profile (check its login): %w", err)
	}
	parsed, err := arn.Parse(aws.ToString(identity.Arn))
	if err != nil || parsed.AccountID == "" || parsed.AccountID != aws.ToString(identity.Account) {
		return BucketPlan{}, fmt.Errorf("AWS returned an invalid account identity")
	}
	plan := BucketPlan{Name: name, Region: b.region, Account: parsed.AccountID, Partition: parsed.Partition}
	b.plan = &plan
	b.create = create
	return plan, nil
}

func (b *bucketSetup) matches(p BucketPlan) bool { return b.plan != nil && p == *b.plan }

// Create only touches a newly generated name. It never adopts or deletes a bucket.
func (b *bucketSetup) Create(ctx context.Context, p BucketPlan) error {
	if !b.matches(p) || !b.create {
		return fmt.Errorf("bucket creation requires the original reviewed creation plan")
	}
	b.create = false // A creation proposal is single-use even after an ambiguous failure.
	callCtx, cancel := context.WithTimeout(ctx, metadataTimeout)
	_, err := b.client.HeadBucket(callCtx, &s3.HeadBucketInput{Bucket: aws.String(p.Name), ExpectedBucketOwner: aws.String(p.Account)})
	cancel()
	if err == nil {
		return fmt.Errorf("bucket already exists; choose the existing-bucket flow instead")
	}
	if !isMissing(err) {
		return fmt.Errorf("cannot establish that the generated bucket name is unused: %w", err)
	}
	in := &s3.CreateBucketInput{Bucket: aws.String(p.Name), ObjectOwnership: st.ObjectOwnershipBucketOwnerEnforced}
	if p.Region != "us-east-1" {
		in.CreateBucketConfiguration = &st.CreateBucketConfiguration{LocationConstraint: st.BucketLocationConstraint(p.Region)}
	}
	callCtx, cancel = context.WithTimeout(ctx, metadataTimeout)
	// CreateBucket retries can reset ACLs on an existing us-east-1 bucket.
	_, err = b.client.CreateBucket(callCtx, in, func(o *s3.Options) { o.Retryer = aws.NopRetryer{} })
	cancel()
	if err != nil {
		return fmt.Errorf("creation was not confirmed for %s; check AWS before retrying with a new generated name; no existing bucket was configured: %w", p.Name, err)
	}
	policy, err := httpsBucketPolicy(p)
	if err != nil {
		return err
	}
	steps := []struct {
		name string
		run  func(context.Context) error
	}{
		{"Block Public Access", func(c context.Context) error {
			_, e := b.client.PutPublicAccessBlock(c, &s3.PutPublicAccessBlockInput{Bucket: aws.String(p.Name), ExpectedBucketOwner: aws.String(p.Account), PublicAccessBlockConfiguration: &st.PublicAccessBlockConfiguration{BlockPublicAcls: aws.Bool(true), IgnorePublicAcls: aws.Bool(true), BlockPublicPolicy: aws.Bool(true), RestrictPublicBuckets: aws.Bool(true)}})
			return e
		}},
		{"SSE-S3 encryption", func(c context.Context) error {
			_, e := b.client.PutBucketEncryption(c, &s3.PutBucketEncryptionInput{Bucket: aws.String(p.Name), ExpectedBucketOwner: aws.String(p.Account), ServerSideEncryptionConfiguration: &st.ServerSideEncryptionConfiguration{Rules: []st.ServerSideEncryptionRule{{ApplyServerSideEncryptionByDefault: &st.ServerSideEncryptionByDefault{SSEAlgorithm: st.ServerSideEncryptionAes256}}}}})
			return e
		}},
		{"versioning", func(c context.Context) error {
			_, e := b.client.PutBucketVersioning(c, &s3.PutBucketVersioningInput{Bucket: aws.String(p.Name), ExpectedBucketOwner: aws.String(p.Account), VersioningConfiguration: &st.VersioningConfiguration{Status: st.BucketVersioningStatusEnabled}})
			return e
		}},
		{"multipart cleanup", func(c context.Context) error {
			_, e := b.client.PutBucketLifecycleConfiguration(c, &s3.PutBucketLifecycleConfigurationInput{Bucket: aws.String(p.Name), ExpectedBucketOwner: aws.String(p.Account), LifecycleConfiguration: &st.BucketLifecycleConfiguration{Rules: []st.LifecycleRule{{ID: aws.String("abort-incomplete-uploads"), Status: st.ExpirationStatusEnabled, Filter: &st.LifecycleRuleFilter{Prefix: aws.String("")}, AbortIncompleteMultipartUpload: &st.AbortIncompleteMultipartUpload{DaysAfterInitiation: aws.Int32(7)}}}}})
			return e
		}},
		{"HTTPS-only policy", func(c context.Context) error {
			_, e := b.client.PutBucketPolicy(c, &s3.PutBucketPolicyInput{Bucket: aws.String(p.Name), ExpectedBucketOwner: aws.String(p.Account), Policy: aws.String(policy)})
			return e
		}},
	}
	for _, step := range steps {
		callCtx, cancel = context.WithTimeout(ctx, metadataTimeout)
		err = step.run(callCtx)
		cancel()
		if err != nil {
			return fmt.Errorf("bucket %s was created in %s but %s failed. It has not been selected, and was not deleted. Finish its settings using the existing-bucket checklist, then use that flow: %w", p.Name, p.Region, step.name, err)
		}
	}
	return nil
}

func httpsBucketPolicy(p BucketPlan) (string, error) {
	data, err := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]any{"Sid": "DenyInsecureTransport", "Effect": "Deny", "Principal": "*", "Action": "s3:*", "Resource": []string{"arn:" + p.Partition + ":s3:::" + p.Name, "arn:" + p.Partition + ":s3:::" + p.Name + "/*"}, "Condition": map[string]any{"Bool": map[string]string{"aws:SecureTransport": "false", "aws:PrincipalIsAWSService": "false"}}}}})
	return string(data), err
}

// Check reads bucket controls without altering an existing bucket.
func (b *bucketSetup) Check(ctx context.Context, p BucketPlan) error {
	if !b.matches(p) {
		return fmt.Errorf("bucket validation requires the reviewed plan")
	}
	callCtx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	owner, name := aws.String(p.Account), aws.String(p.Name)
	head, err := b.client.HeadBucket(callCtx, &s3.HeadBucketInput{Bucket: name, ExpectedBucketOwner: owner})
	if err != nil {
		return fmt.Errorf("cannot inspect bucket ownership/access (setup needs s3:ListBucket): %w", err)
	}
	if aws.ToString(head.BucketRegion) != p.Region {
		return fmt.Errorf("bucket region is %q; select that region rather than %q", aws.ToString(head.BucketRegion), p.Region)
	}
	public, err := b.client.GetPublicAccessBlock(callCtx, &s3.GetPublicAccessBlockInput{Bucket: name, ExpectedBucketOwner: owner})
	if err != nil {
		return fmt.Errorf("read Block Public Access: %w", err)
	}
	v := public.PublicAccessBlockConfiguration
	if v == nil || !aws.ToBool(v.BlockPublicAcls) || !aws.ToBool(v.IgnorePublicAcls) || !aws.ToBool(v.BlockPublicPolicy) || !aws.ToBool(v.RestrictPublicBuckets) {
		return fmt.Errorf("enable all four Block Public Access settings")
	}
	ownership, err := b.client.GetBucketOwnershipControls(callCtx, &s3.GetBucketOwnershipControlsInput{Bucket: name, ExpectedBucketOwner: owner})
	if err != nil {
		return fmt.Errorf("read Object Ownership: %w", err)
	}
	if ownership.OwnershipControls == nil || len(ownership.OwnershipControls.Rules) != 1 || ownership.OwnershipControls.Rules[0].ObjectOwnership != st.ObjectOwnershipBucketOwnerEnforced {
		return fmt.Errorf("set Object Ownership to Bucket owner enforced (ACLs disabled)")
	}
	encryption, err := b.client.GetBucketEncryption(callCtx, &s3.GetBucketEncryptionInput{Bucket: name, ExpectedBucketOwner: owner})
	if err != nil {
		return fmt.Errorf("read default encryption: %w", err)
	}
	if encryption.ServerSideEncryptionConfiguration == nil || len(encryption.ServerSideEncryptionConfiguration.Rules) != 1 || encryption.ServerSideEncryptionConfiguration.Rules[0].ApplyServerSideEncryptionByDefault == nil || encryption.ServerSideEncryptionConfiguration.Rules[0].ApplyServerSideEncryptionByDefault.SSEAlgorithm != st.ServerSideEncryptionAes256 {
		return fmt.Errorf("set default encryption to SSE-S3 (AES-256)")
	}
	version, err := b.client.GetBucketVersioning(callCtx, &s3.GetBucketVersioningInput{Bucket: name, ExpectedBucketOwner: owner})
	if err != nil {
		return fmt.Errorf("read versioning: %w", err)
	}
	if version.Status != st.BucketVersioningStatusEnabled {
		return fmt.Errorf("enable bucket versioning")
	}
	lifecycle, err := b.client.GetBucketLifecycleConfiguration(callCtx, &s3.GetBucketLifecycleConfigurationInput{Bucket: name, ExpectedBucketOwner: owner})
	if err != nil {
		return fmt.Errorf("read lifecycle configuration: %w", err)
	}
	cleanup := false
	for _, rule := range lifecycle.Rules {
		if rule.Status != st.ExpirationStatusEnabled {
			continue
		}
		if rule.Expiration != nil || len(rule.Transitions) > 0 || rule.NoncurrentVersionExpiration != nil || len(rule.NoncurrentVersionTransitions) > 0 {
			return fmt.Errorf("remove enabled expiration/archive rules from this dedicated bucket before using it")
		}
		if rule.AbortIncompleteMultipartUpload != nil && aws.ToInt32(rule.AbortIncompleteMultipartUpload.DaysAfterInitiation) == 7 && allObjects(rule) {
			cleanup = true
		}
	}
	if !cleanup {
		return fmt.Errorf("add a bucket-wide lifecycle rule to abort incomplete multipart uploads after 7 days")
	}
	policy, err := b.client.GetBucketPolicy(callCtx, &s3.GetBucketPolicyInput{Bucket: name, ExpectedBucketOwner: owner})
	if err != nil {
		return fmt.Errorf("read bucket policy: %w", err)
	}
	if !hasHTTPSPolicy(aws.ToString(policy.Policy), p) {
		return fmt.Errorf("bucket policy must deny non-HTTPS access and avoid public/cross-account Allow grants; use explicit same-account principals and the documented HTTPS-only policy")
	}
	return nil
}

func hasHTTPSPolicy(policy string, p BucketPlan) bool {
	var doc struct {
		Statement []struct {
			Effect    string
			Action    any
			Principal any
			Resource  any
			Condition map[string]map[string]any
		}
	}
	if json.Unmarshal([]byte(policy), &doc) != nil {
		return false
	}
	includes := func(v any, want string) bool {
		if s, ok := v.(string); ok {
			return s == want
		}
		if list, ok := v.([]any); ok {
			for _, entry := range list {
				if entry == want {
					return true
				}
			}
		}
		return false
	}
	bucketARN := "arn:" + p.Partition + ":s3:::" + p.Name
	for _, statement := range doc.Statement {
		if statement.Effect != "Allow" {
			continue
		}
		principal, ok := statement.Principal.(map[string]any)
		if !ok || len(principal) != 1 {
			return false
		}
		var identities []any
		switch value := principal["AWS"].(type) {
		case string:
			identities = []any{value}
		case []any:
			identities = value
		default:
			return false
		}
		for _, value := range identities {
			identity, ok := value.(string)
			if !ok {
				return false
			}
			if identity == p.Account {
				continue
			}
			parsed, err := arn.Parse(identity)
			if err != nil || parsed.AccountID != p.Account {
				return false
			}
		}
	}
	for _, s := range doc.Statement {
		principal := s.Principal == "*"
		if m, ok := s.Principal.(map[string]any); ok {
			principal = includes(m["AWS"], "*")
		}
		bools := s.Condition["Bool"]
		falseValue := func(v any) bool { return v == "false" || v == false }
		unrestricted := len(s.Condition) == 1 && len(bools) >= 1 && len(bools) <= 2
		for key, value := range bools {
			if key != "aws:SecureTransport" && key != "aws:PrincipalIsAWSService" {
				unrestricted = false
			}
			if !falseValue(value) {
				unrestricted = false
			}
		}
		if unrestricted && s.Effect == "Deny" && principal && includes(s.Action, "s3:*") && includes(s.Resource, bucketARN) && includes(s.Resource, bucketARN+"/*") && falseValue(bools["aws:SecureTransport"]) {
			return true
		}
	}
	return false
}

func allObjects(rule st.LifecycleRule) bool {
	if rule.Filter == nil {
		//nolint:staticcheck // S3 still returns legacy Prefix; ignoring it could accept a cleanup rule scoped to only some objects.
		return aws.ToString(rule.Prefix) == ""
	}
	f := rule.Filter
	return aws.ToString(f.Prefix) == "" && f.And == nil && f.Tag == nil && f.ObjectSizeGreaterThan == nil && f.ObjectSizeLessThan == nil
}
