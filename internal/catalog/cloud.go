package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	st "github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager/types"
	"github.com/aws/aws-sdk-go-v2/service/backup"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
)

// RemoteMedia describes a streaming cloud preview.
type RemoteMedia struct {
	Body   io.ReadCloser
	Length int64
	Range  string
	Type   string
}

// Cloud is the migration boundary; implementations must verify bytes before indexing.
type Cloud interface {
	ValidateCatalog(context.Context) error
	Ensure(context.Context, Asset, *os.File) error
	Verify(context.Context, Asset) error
	Save(context.Context, Asset, string) error
	List(context.Context, func(Asset) error) error
	Read(context.Context, Asset, string) (RemoteMedia, error)
}

// NewDestinationCloud prepares the selected migration format.
func NewDestinationCloud(ctx context.Context, o Options, profile string) (*AWSCloud, error) {
	c, err := NewAWSCloud(ctx, o.Region, o.Bucket, o.Table, o.Library, profile)
	if err != nil {
		return nil, err
	}
	c.version = o.CatalogVersion
	return c, nil
}

// AWSCloud uses the host's standard AWS credential chain, including SSO profiles.
type AWSCloud struct {
	credentials            *aws.CredentialsCache
	identityClient         *sts.Client
	roles                  *iam.Client
	backups                *backup.Client
	version                int
	identity               string
	s3                     *s3.Client
	ddb                    *dynamodb.Client
	upload                 *transfermanager.Client
	bucket, table, library string
}

func uploadSettings(o *transfermanager.Options) {
	o.Concurrency = 3
	o.PartSizeBytes = 16 << 20
}

// NewAWSCloud configures clients without accessing or creating cloud resources.
func NewAWSCloud(ctx context.Context, region, bucket, table, library, profile string) (*AWSCloud, error) {
	cfg, err := loadAWSConfig(ctx, region, profile)
	if err != nil {
		return nil, err
	}
	sc := s3.NewFromConfig(cfg)
	cache, _ := cfg.Credentials.(*aws.CredentialsCache)
	return &AWSCloud{
		credentials:    cache,
		identityClient: sts.NewFromConfig(cfg),
		roles:          iam.NewFromConfig(cfg),
		backups:        backup.NewFromConfig(cfg),
		s3:             sc, ddb: dynamodb.NewFromConfig(cfg), upload: transfermanager.New(sc, uploadSettings), bucket: bucket, table: table, library: library}, nil
}

func (c *AWSCloud) key(id string) map[string]dt.AttributeValue {
	return map[string]dt.AttributeValue{"PK": &dt.AttributeValueMemberS{Value: "LIBRARY#" + c.library}, "SK": &dt.AttributeValueMemberS{Value: "MEDIA#" + id}}
}

func isMissing(err error) bool {
	var api smithy.APIError
	return errors.As(err, &api) && (api.ErrorCode() == "NotFound" || api.ErrorCode() == "NoSuchKey" || api.ErrorCode() == "404")
}

// Ensure reuses an existing matching object or uploads and verifies one new object.
func (c *AWSCloud) Ensure(ctx context.Context, a Asset, f *os.File) (err error) {
	if c.version == 2 {
		if activeWrite(ctx) == nil {
			ctx, err = c.beginWrite(ctx, nil, a.ID, "", "ensure")
			if err != nil {
				return err
			}
			defer func() { err = c.finishWrite(ctx, err) }()
			if _, err = c.prepareWrite(ctx, Item{Asset: a}, f != nil); err != nil {
				return err
			}
		} else if w := activeWrite(ctx); w.ID != a.ID || w.Phase != held {
			return errUnsafeWrite
		}
	}
	_, err = c.s3.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(a.Key)})
	if err == nil {
		return c.Verify(ctx, a)
	}
	if !isMissing(err) && !isDenied(err) {
		return err
	}
	if f == nil {
		if !isMissing(err) {
			return err
		}
		return fmt.Errorf("object missing and no local media is available")
	}
	uploader := c.upload
	if c.version == 2 {
		if _, err = c.checkWrite(ctx, a.ID); err != nil {
			return err
		}
		if err = c.startObjectWrite(ctx); err != nil {
			return err
		}
		uploader = transfermanager.New(s3.New(c.s3.Options(), noWriteRetry), uploadSettings)
	}
	_, err = uploader.UploadObject(ctx, &transfermanager.UploadObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(a.Key), Body: f, ContentType: aws.String(mediaType(a.Name)), Metadata: map[string]string{"sha256": a.ID}, IfNoneMatch: aws.String("*"), StorageClass: st.StorageClassStandard, ChecksumAlgorithm: st.ChecksumAlgorithmSha256})
	if c.version == 2 {
		err = c.endObjectWrite(ctx, err)
		if errors.Is(err, errUnsafeWrite) {
			return err
		}
	}
	if err != nil {
		var api smithy.APIError
		if !errors.As(err, &api) || (api.ErrorCode() != "PreconditionFailed" && api.ErrorCode() != "ConditionalRequestConflict") {
			return err
		}
	}
	return c.Verify(ctx, a)
}

// Verify hashes the actual remote bytes, including multipart objects, before declaring success.
func (c *AWSCloud) Verify(ctx context.Context, a Asset) error {
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(a.Key)})
	if err != nil {
		return err
	}
	defer func() { _ = out.Body.Close() }()
	if out.ContentLength != nil && *out.ContentLength != a.Size {
		return fmt.Errorf("S3 size verification failed for %s", a.ID)
	}
	id, n, err := hashReader(ctx, out.Body)
	if err != nil {
		return err
	}
	if id != a.ID || n != a.Size {
		return fmt.Errorf("S3 content verification failed for %s", a.ID)
	}
	return nil
}

// Save uses optimistic concurrency so a stale device cannot overwrite remote tags.
func (c *AWSCloud) Save(ctx context.Context, a Asset, expected string) (err error) {
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	if c.version == 2 {
		ctx, err = c.beginWrite(ctx, nil, a.ID, expected, "save")
		if err != nil {
			return err
		}
		defer func() { err = c.finishWrite(ctx, err) }()
		item := Item{Asset: a, CloudRevision: expected}
		if _, err = c.prepareWrite(ctx, item, false); err != nil {
			return err
		}
		return c.saveGallery(ctx, &item, nil, "", nil)
	}
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	item := c.key(a.ID)
	item["data"] = &dt.AttributeValueMemberS{Value: string(data)}
	item["revision"] = &dt.AttributeValueMemberS{Value: a.Revision}
	in := &dynamodb.PutItemInput{TableName: aws.String(c.table), Item: item, ConditionExpression: aws.String("attribute_not_exists(PK)")}
	if expected != "" {
		in.ConditionExpression = aws.String("#r = :expected AND attribute_not_exists(cloudTrashed) AND attribute_not_exists(browsePK)")
		in.ExpressionAttributeNames = map[string]string{"#r": "revision"}
		in.ExpressionAttributeValues = map[string]dt.AttributeValue{":expected": &dt.AttributeValueMemberS{Value: expected}}
	}
	_, err = c.ddb.PutItem(ctx, in)
	if err != nil {
		// A lost response may have committed. Accept only this exact revision and payload.
		out, getErr := c.ddb.GetItem(ctx, &dynamodb.GetItemInput{TableName: aws.String(c.table), Key: c.key(a.ID), ConsistentRead: aws.Bool(true)})
		if getErr == nil {
			if v, ok := out.Item["data"].(*dt.AttributeValueMemberS); ok && v.Value == string(data) {
				return nil
			}
		}
	}
	return err
}

// List retrieves every page in this library's strongly consistent base-table query.
func (c *AWSCloud) List(ctx context.Context, fn func(Asset) error) error {
	return c.listRecords(ctx, func(a Asset, _ record) error { return fn(a) })
}

func (c *AWSCloud) listRecords(ctx context.Context, fn func(Asset, record) error) error {
	if c.version != 0 {
		if err := c.checkFormat(ctx); err != nil {
			return err
		}
	}
	in := &dynamodb.QueryInput{TableName: aws.String(c.table), KeyConditionExpression: aws.String("PK = :pk AND begins_with(SK, :prefix)"), ExpressionAttributeValues: map[string]dt.AttributeValue{":pk": &dt.AttributeValueMemberS{Value: "LIBRARY#" + c.library}, ":prefix": &dt.AttributeValueMemberS{Value: "MEDIA#"}}, ConsistentRead: aws.Bool(true)}
	for {
		pageCtx, cancel := context.WithTimeout(ctx, metadataTimeout)
		out, err := c.ddb.Query(pageCtx, in)
		cancel()
		if err != nil {
			return err
		}
		for _, item := range out.Items {
			v, ok := item["data"].(*dt.AttributeValueMemberS)
			if !ok {
				return fmt.Errorf("invalid catalog record")
			}
			var a Asset
			if err = json.Unmarshal([]byte(v.Value), &a); err != nil {
				return err
			}

			for key, expected := range map[string]string{"PK": "LIBRARY#" + c.library, "SK": "MEDIA#" + a.ID, "revision": a.Revision} {
				actual, ok := item[key].(*dt.AttributeValueMemberS)
				if !ok || actual.Value != expected {
					return fmt.Errorf("inconsistent cloud catalog record")
				}
			}
			if err = ctx.Err(); err != nil {
				return err
			}
			if c.version == 2 {
				a.dateOrigin = attrText(item, "dateOrigin")
				if _, ok := item["cloudTrashed"].(*dt.AttributeValueMemberBOOL); !ok || (a.dateOrigin != "unknown" && a.dateOrigin != "manual" && a.dateOrigin != "recovered") {
					return fmt.Errorf("invalid v2 media record")
				}
			}
			if err = fn(a, item); err != nil {
				return err
			}
		}
		if len(out.LastEvaluatedKey) == 0 {
			return nil
		}
		in.ExclusiveStartKey = out.LastEvaluatedKey
	}
}

// Read streams an object through the authenticated local server, supporting video ranges.
func (c *AWSCloud) Read(ctx context.Context, a Asset, r string) (RemoteMedia, error) {
	in := &s3.GetObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(a.Key)}
	if r != "" {
		in.Range = aws.String(r)
	}
	out, err := c.s3.GetObject(ctx, in)
	if err != nil {
		return RemoteMedia{}, err
	}
	return RemoteMedia{out.Body, aws.ToInt64(out.ContentLength), aws.ToString(out.ContentRange), mediaType(a.Name)}, nil
}

func mediaType(name string) string {
	t := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	if t == "" {
		return "application/octet-stream"
	}
	return t
}

func hashReader(ctx context.Context, r io.Reader) (string, int64, error) {
	h := sha256.New()
	var n int64
	buf := make([]byte, 128<<10)
	for {
		if err := ctx.Err(); err != nil {
			return "", n, err
		}
		nr, err := r.Read(buf)
		if nr > 0 {
			_, _ = h.Write(buf[:nr])
			n += int64(nr)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", n, err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// Keep SDK operation contexts bounded for metadata calls, never whole media transfers.
const metadataTimeout = 30 * time.Second

func isDenied(err error) bool {
	var api smithy.APIError
	return errors.As(err, &api) && (api.ErrorCode() == "Forbidden" || api.ErrorCode() == "AccessDenied" || api.ErrorCode() == "403")
}

func loadAWSConfig(ctx context.Context, region, profile string) (aws.Config, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 15 * time.Second
	transport.ResponseHeaderTimeout = 60 * time.Second
	options := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(region), awsconfig.WithHTTPClient(&http.Client{Transport: transport})}
	if profile != "" {
		options = append(options, awsconfig.WithSharedConfigProfile(profile))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return aws.Config{}, err
	}
	return cfg, nil
}

// ValidateCatalog verifies the existing table before storage setup can create a bucket or bind a workspace.
func (c *AWSCloud) ValidateCatalog(ctx context.Context) error {
	_, err := c.validatedTable(ctx)
	return err
}

func (c *AWSCloud) validatedTable(ctx context.Context) (*dt.TableDescription, error) {
	callCtx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	out, err := c.ddb.DescribeTable(callCtx, &dynamodb.DescribeTableInput{TableName: aws.String(c.table)})
	if err != nil {
		return nil, fmt.Errorf("inspect existing DynamoDB table (setup needs dynamodb:DescribeTable): %w", err)
	}
	if out.Table == nil || out.Table.TableStatus != dt.TableStatusActive {
		return nil, fmt.Errorf("wait for the DynamoDB table to become ACTIVE")
	}
	if len(out.Table.KeySchema) != 2 {
		return nil, fmt.Errorf("DynamoDB table must have string partition key PK and string sort key SK")
	}
	keys := map[string]dt.KeyType{}
	for _, key := range out.Table.KeySchema {
		keys[aws.ToString(key.AttributeName)] = key.KeyType
	}
	attributes := map[string]dt.ScalarAttributeType{}
	for _, attribute := range out.Table.AttributeDefinitions {
		attributes[aws.ToString(attribute.AttributeName)] = attribute.AttributeType
	}
	if keys["PK"] != dt.KeyTypeHash || keys["SK"] != dt.KeyTypeRange || attributes["PK"] != dt.ScalarAttributeTypeS || attributes["SK"] != dt.ScalarAttributeTypeS {
		return nil, fmt.Errorf("DynamoDB table must have string partition key PK and string sort key SK")
	}
	return out.Table, c.validateBrowse(ctx, out.Table, attributes)
}
