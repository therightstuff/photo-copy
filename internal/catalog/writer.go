package catalog

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

const (
	producerPrefix = "PRODUCER#"
	writePrefix    = "WRITE#"
	acquiring      = "acquiring"
	held           = "held"
	uploading      = "uploading"
	committing     = "committing"
	committed      = "committed"
	releasing      = "releasing"
	migrationWrite = "migration"
	resumeWrite    = "resume"
)

var errUnsafeWrite = errors.New("gallery publication stopped")

type writeKey struct{}

// One operation owns the original and both preview slots. Only the calling
// goroutine advances the journal, outside the transfer manager's worker pool.
type galleryWrite struct {
	ID, Owner, Identity, Library, Table, Bucket, Workspace, Host string
	Kind, Expected, Revision, Phase, Request, Change             string
	store                                                        *Store
}

func activeWrite(ctx context.Context) *galleryWrite {
	w, _ := ctx.Value(writeKey{}).(*galleryWrite)
	return w
}

func (w *galleryWrite) recoveryError(err error) error {
	return fmt.Errorf("%w: library %s file %s (%s) needs operator recovery: %w", errUnsafeWrite, w.Library, w.ID, w.Phase, err)
}

func (c *AWSCloud) writeControl(ctx context.Context, w *galleryWrite) (record, uint64, error) {
	r, n, err := c.control(ctx)
	if err != nil {
		return nil, 0, err
	}
	gen, err := attrNumber(r, "generation")
	if err != nil {
		return nil, 0, err
	}
	if galleryIdentity(r, gen) != w.Identity || w.Library != c.library || w.Table != c.table || w.Bucket != c.bucket {
		return nil, 0, errors.New("gallery destination changed")
	}
	return r, n, nil
}

func (c *AWSCloud) controlCheck(control record) dt.TransactWriteItem {
	return dt.TransactWriteItem{ConditionCheck: &dt.ConditionCheck{
		TableName: aws.String(c.table), Key: c.record("CONTROL"),
		ConditionExpression:       aws.String("#state = :ready AND schemaVersion = :v AND catalogId = :id AND generation = :gen"),
		ExpressionAttributeNames:  map[string]string{"#state": "state"},
		ExpressionAttributeValues: record{":ready": strAttr("ready"), ":v": numAttr(2), ":id": control["catalogId"], ":gen": control["generation"]},
	}}
}

func (c *AWSCloud) releaseAction(w *galleryWrite) dt.TransactWriteItem {
	return dt.TransactWriteItem{Delete: &dt.Delete{
		TableName: aws.String(c.table), Key: c.record(writePrefix + w.ID),
		ConditionExpression:       aws.String("#owner = :owner"),
		ExpressionAttributeNames:  map[string]string{"#owner": "owner"},
		ExpressionAttributeValues: record{":owner": strAttr(w.Owner)},
	}}
}

func (c *AWSCloud) transact(ctx context.Context, w *galleryWrite, actions []dt.TransactWriteItem) error {
	call, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	_, err := c.ddb.TransactWriteItems(call, &dynamodb.TransactWriteItemsInput{TransactItems: actions, ClientRequestToken: aws.String(w.Request)}, func(o *dynamodb.Options) { o.Retryer = aws.NopRetryer{} })
	return err
}

func (c *AWSCloud) beginWrite(ctx context.Context, store *Store, id, expected, kind string) (context.Context, error) {
	if !validID(id) || activeWrite(ctx) != nil {
		return ctx, errors.New("invalid or nested gallery write")
	}
	control, _, err := c.control(ctx)
	if err != nil {
		return ctx, err
	}
	gen, err := attrNumber(control, "generation")
	if err != nil {
		return ctx, err
	}
	w := &galleryWrite{
		ID: id, Expected: expected, Kind: kind, Owner: producerPrefix + revision(),
		Identity: galleryIdentity(control, gen), Library: c.library, Table: c.table,
		Bucket: c.bucket, store: store, Request: revision(),
	}
	if store != nil {
		w.Workspace = store.db.Path()
		// Without a stable host name we can still publish, but cannot
		// establish the workspace's origin for automatic recovery.
		if host, hostErr := os.Hostname(); hostErr == nil {
			w.Host = host
		}
	}
	if err = w.persist(acquiring); err != nil {
		return ctx, err
	}
	lock := c.record(writePrefix + id)
	lock["owner"] = strAttr(w.Owner)
	put := dt.TransactWriteItem{Put: &dt.Put{TableName: aws.String(c.table), Item: lock, ConditionExpression: aws.String("attribute_not_exists(PK)")}}
	if err = c.transact(ctx, w, []dt.TransactWriteItem{c.controlCheck(control), put}); err != nil {
		read, cancel := context.WithTimeout(context.WithoutCancel(ctx), metadataTimeout)
		defer cancel()
		got, readErr := c.readRecord(read, writePrefix+id)
		if readErr != nil {
			return ctx, w.recoveryError(errors.Join(err, readErr))
		}
		owner := attrText(got, "owner")
		if owner != w.Owner {
			var canceled *dt.TransactionCanceledException
			if errors.As(err, &canceled) || rejectedWrite(err) {
				if clearErr := w.clear(); clearErr != nil {
					return ctx, errors.Join(err, clearErr)
				}
			} else if len(got) == 0 {
				return ctx, w.recoveryError(err)
			}
			if len(got) == 0 {
				return ctx, err
			}
			if validOwner(owner, producerPrefix) || validOwner(owner, "PURGE#") {
				return ctx, fmt.Errorf("gallery file %s busy; retry after the current operation finishes", id)
			}
			return ctx, fmt.Errorf("malformed gallery lock for %s", id)
		}
		if _, _, err = c.writeControl(read, w); err != nil {
			return ctx, w.recoveryError(err)
		}
	}
	if err = w.persist(held); err != nil {
		return ctx, w.recoveryError(err)
	}
	return context.WithValue(ctx, writeKey{}, w), nil
}

func validOwner(owner, prefix string) bool {
	return strings.HasPrefix(owner, prefix) && strings.TrimSpace(strings.TrimPrefix(owner, prefix)) != ""
}

func (c *AWSCloud) checkWrite(ctx context.Context, id string) (record, error) {
	w := activeWrite(ctx)
	if w == nil || w.ID != id || w.Phase != held {
		return nil, errUnsafeWrite
	}
	if _, _, err := c.writeControl(ctx, w); err != nil {
		return nil, errors.Join(errUnsafeWrite, err)
	}
	lock, err := c.readRecord(ctx, writePrefix+id)
	if err != nil {
		return nil, errors.Join(errUnsafeWrite, err)
	}
	if attrText(lock, "owner") != w.Owner {
		return nil, fmt.Errorf("%w: lost gallery lock for %s", errUnsafeWrite, id)
	}
	row, err := c.readRecord(ctx, "MEDIA#"+id)
	if err != nil {
		return nil, errors.Join(errUnsafeWrite, err)
	}
	rev := attrText(row, "revision")
	if len(row) > 0 && rev == "" {
		return nil, fmt.Errorf("%w: invalid gallery revision", errUnsafeWrite)
	}
	if rev != w.Expected && (rev == "" || rev != w.Revision) {
		return nil, fmt.Errorf("%w: gallery revision conflict; refresh cloud", errUnsafeWrite)
	}
	return row, nil
}

func (c *AWSCloud) finishWrite(ctx context.Context, result error) error {
	w := activeWrite(ctx)
	if w.Phase == committed {
		if result != nil || w.Kind == migrationWrite || w.Kind == resumeWrite {
			return result
		}
		return errors.Join(result, w.clear())
	}
	if w.Phase != held {
		if errors.Is(result, errUnsafeWrite) {
			return result
		}
		return w.recoveryError(errors.Join(result, errors.New("remote outcome uncertain")))
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), metadataTimeout)
	defer cancel()
	if err := c.releaseWrite(cleanup, w); err != nil {
		return errors.Join(result, w.recoveryError(err))
	}
	return result
}

func (c *AWSCloud) releaseWrite(ctx context.Context, w *galleryWrite) error {
	control, _, err := c.writeControl(ctx, w)
	if err != nil {
		return err
	}
	w.Request = revision()
	if err = w.persist(releasing); err != nil {
		return err
	}
	if err = c.transact(ctx, w, []dt.TransactWriteItem{c.controlCheck(control), c.releaseAction(w)}); err != nil {
		return err
	}
	return w.clear()
}

// An automatic retry could hide an earlier PUT whose outcome remains unknown.
func noWriteRetry(o *s3.Options) { o.Retryer = aws.NopRetryer{} }

func rejectedWrite(err error) bool {
	var joined interface{ Unwrap() []error }
	var api smithy.APIError
	if errors.As(err, &joined) || !errors.As(err, &api) {
		return false
	}
	switch api.ErrorCode() {
	case "PreconditionFailed", "ConditionalRequestConflict":
		return true
	case "RequestTimeout", "RequestTimeoutException", "TransactionInProgressException":
		return false
	default:
		return api.ErrorFault() == smithy.FaultClient
	}
}

func (c *AWSCloud) startObjectWrite(ctx context.Context) error {
	w := activeWrite(ctx)
	if w == nil || w.Phase != held {
		return errUnsafeWrite
	}
	if err := w.persist(uploading); err != nil {
		return errors.Join(errUnsafeWrite, err)
	}
	return nil
}

func (c *AWSCloud) endObjectWrite(ctx context.Context, err error) error {
	w := activeWrite(ctx)
	if err != nil && !rejectedWrite(err) {
		return w.recoveryError(err)
	}
	if saveErr := w.persist(held); saveErr != nil {
		return w.recoveryError(errors.Join(err, saveErr))
	}
	return err
}

// A queued retry or a standalone metadata save cannot turn a removal into a
// fresh import. Only an explicit selection with verified local bytes can.
func (c *AWSCloud) prepareWrite(ctx context.Context, item Item, local bool) (bool, error) {
	w := activeWrite(ctx)
	a := item.Asset
	w.Revision = a.Revision
	row, err := c.checkWrite(ctx, a.ID)
	if err != nil {
		return false, err
	}
	if len(row) > 0 {
		if w.Kind != "ensure" {
			if _, _, err = galleryData(row, item); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	removed, err := c.readRecord(ctx, "REMOVED#"+a.ID)
	if err != nil || len(removed) == 0 {
		return false, err
	}
	seq, err := attrNumber(removed, "sequence")
	if err != nil {
		return false, err
	}
	_, n, err := c.writeControl(ctx, w)
	if err != nil {
		return false, err
	}
	if seq == 0 || seq > n || attrText(removed, "revision") == "" {
		return false, errors.New("invalid gallery removal record")
	}
	if w.Kind != migrationWrite || !local {
		return false, errors.New("gallery media was removed; refresh cloud and select the local file again to migrate")
	}
	w.Revision = revision()
	return true, w.persist(held)
}
