package catalog

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type record = map[string]dt.AttributeValue

func strAttr(s string) dt.AttributeValue { return &dt.AttributeValueMemberS{Value: s} }
func numAttr(n uint64) dt.AttributeValue {
	return &dt.AttributeValueMemberN{Value: strconv.FormatUint(n, 10)}
}
func attrText(r record, k string) string {
	if v, ok := r[k].(*dt.AttributeValueMemberS); ok {
		return v.Value
	}
	return ""
}
func attrNumber(r record, k string) (uint64, error) {
	v, ok := r[k].(*dt.AttributeValueMemberN)
	if !ok {
		return 0, fmt.Errorf("missing numeric %s", k)
	}
	return strconv.ParseUint(v.Value, 10, 64)
}
func (c *AWSCloud) record(sk string) record {
	return record{"PK": strAttr("LIBRARY#" + c.library), "SK": strAttr(sk)}
}
func (c *AWSCloud) readRecord(ctx context.Context, sk string) (record, error) {
	call, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	out, err := c.ddb.GetItem(call, &dynamodb.GetItemInput{TableName: aws.String(c.table), Key: c.record(sk), ConsistentRead: aws.Bool(true)})
	if err != nil {
		return nil, err
	}
	if len(out.Item) > 0 && (attrText(out.Item, "PK") != "LIBRARY#"+c.library || attrText(out.Item, "SK") != sk) {
		return nil, fmt.Errorf("unexpected catalog key")
	}
	return out.Item, nil
}

func (c *AWSCloud) validateBrowse(ctx context.Context, t *dt.TableDescription, attrs map[string]dt.ScalarAttributeType) error {
	for _, index := range t.GlobalSecondaryIndexes {
		if aws.ToString(index.IndexName) != "Browse" {
			continue
		}
		if c.version != 2 {
			return fmt.Errorf("the Browse table requires v2, choose a separate v1 table")
		}
		keys := map[string]dt.KeyType{}
		for _, k := range index.KeySchema {
			keys[aws.ToString(k.AttributeName)] = k.KeyType
		}
		if index.IndexStatus == dt.IndexStatusActive && index.Projection != nil && index.Projection.ProjectionType == dt.ProjectionTypeKeysOnly && len(index.KeySchema) == 2 && keys["browsePK"] == dt.KeyTypeHash && keys["browseSK"] == dt.KeyTypeRange && attrs["browsePK"] == "S" && attrs["browseSK"] == "S" {
			return c.checkFormat(ctx)
		}
	}
	if c.version == 2 {
		return fmt.Errorf("v2 requires an active KEYS_ONLY Browse index with string browsePK and browseSK; create a new v2 table or choose v1 for legacy storage")
	}
	if c.version == 1 {
		return c.checkFormat(ctx)
	}
	return nil
}

func galleryIdentity(control record, generation uint64) string {
	return fmt.Sprintf("%s/%d", attrText(control, "catalogId"), generation)
}

// Bind to a specific catalog before publishing the client to the app.
func (c *AWSCloud) identify(ctx context.Context) error {
	r, _, err := c.control(ctx)
	if err != nil {
		return err
	}
	generation, err := attrNumber(r, "generation")
	if err != nil {
		return err
	}
	c.identity = galleryIdentity(r, generation)
	return nil
}

func (c *AWSCloud) checkFormat(ctx context.Context) error {
	_, _, err := c.control(ctx)
	return err
}

func (c *AWSCloud) control(ctx context.Context) (record, uint64, error) {
	r, err := c.readRecord(ctx, "CONTROL")
	if err != nil {
		return nil, 0, err
	}
	if c.version != 2 {
		if len(r) != 0 {
			return nil, 0, fmt.Errorf("refusing legacy writes to a versioned catalog")
		}
		return nil, 0, nil
	}
	version, err := attrNumber(r, "schemaVersion")
	if err != nil || version != 2 || attrText(r, "state") != "ready" || attrText(r, "catalogId") == "" {
		return nil, 0, fmt.Errorf("expected a ready v2 catalog with CONTROL for this library")
	}
	generation, err := attrNumber(r, "generation")
	if err != nil {
		return nil, 0, err
	}
	seq, err := attrNumber(r, "sequence")
	if err != nil || seq == ^uint64(0) {
		return nil, 0, fmt.Errorf("invalid CONTROL sequence")
	}
	if c.identity != "" && c.identity != galleryIdentity(r, generation) {
		return nil, 0, fmt.Errorf("gallery catalog identity or generation changed")
	}
	return r, seq, nil
}

// Merge verified contributions without dropping albums from other workspaces.
func galleryAlbums(old dt.AttributeValue, paths []string) (dt.AttributeValue, error) {
	byKey := map[string]record{}
	if old != nil {
		list, ok := old.(*dt.AttributeValueMemberL)
		if !ok {
			return nil, fmt.Errorf("invalid albums")
		}
		for _, entry := range list.Value {
			m, ok := entry.(*dt.AttributeValueMemberM)
			if !ok {
				return nil, fmt.Errorf("invalid album")
			}
			key := attrText(m.Value, "key")
			if key == "" || byKey[key] != nil {
				return nil, fmt.Errorf("invalid album key")
			}
			byKey[key] = maps.Clone(m.Value)
		}
	}
	for _, p := range paths {
		labels := map[string]string{}
		pos := galleryAlbum(Item{Paths: []string{p}}, "", "", labels)
		if pos.name == "" {
			continue
		}
		label := labels[pos.name]
		m := byKey[pos.name]
		if m == nil {
			m = record{"key": strAttr(pos.name)}
			byKey[pos.name] = m
		} else {
			n, err := strconv.ParseUint(attrText(m, "copy"), 10, 64)
			if err != nil {
				return nil, err
			}
			pos.number = min(n, pos.number)
			label = min(label, attrText(m, "label"))
		}
		m["copy"] = strAttr(strconv.FormatUint(pos.number, 10))
		m["label"] = strAttr(label)
	}
	result := &dt.AttributeValueMemberL{Value: []dt.AttributeValue{}}
	for _, key := range slices.Sorted(maps.Keys(byKey)) {
		result.Value = append(result.Value, &dt.AttributeValueMemberM{Value: byKey[key]})
	}
	return result, nil
}

func galleryData(row record, i Item) (string, Asset, error) {
	var old Asset
	fields := map[string]json.RawMessage{}
	if len(row) > 0 {
		raw := []byte(attrText(row, "data"))
		if json.Unmarshal(raw, &old) != nil || old.ID != i.ID || old.Key != i.Key || old.Size != i.Size || old.Revision == "" || len(old.Tags) > 50 || old.Revision != attrText(row, "revision") || json.Unmarshal(raw, &fields) != nil {
			return "", old, fmt.Errorf("inconsistent gallery media")
		}
		if old.Date.Format(time.RFC3339Nano) != i.Date.Format(time.RFC3339Nano) && !i.DateEdited && attrText(row, "dateOrigin") != "recovered" {
			return "", old, fmt.Errorf("confirm the capture date before replacing a protected date")
		}
	}
	data, err := json.Marshal(i.Asset)
	if err != nil {
		return "", old, err
	}
	var update map[string]json.RawMessage
	if err = json.Unmarshal(data, &update); err != nil {
		return "", old, err
	}
	delete(fields, "rotation")
	if len(row) > 0 && old.Date.Format(time.RFC3339Nano) == i.Date.Format(time.RFC3339Nano) {
		delete(update, "date")
	}
	maps.Copy(fields, update)
	data, err = json.Marshal(fields)
	return string(data), old, err
}

func (c *AWSCloud) saveGallery(ctx context.Context, item *Item, paths []string, payload string, previews func(record) error) error {
	i := *item
	if !validID(i.ID) || i.Revision == "" {
		return fmt.Errorf("invalid gallery ID or revision")
	}
	tags, err := normalizeTags(i.Tags)
	if err != nil {
		return err
	}
	i.Tags = tags
	row, err := c.checkWrite(ctx, i.ID)
	if err != nil {
		return err
	}
	albums, err := galleryAlbums(row["albums"], paths)
	if err != nil {
		return err
	}
	data, old, err := galleryData(row, i)
	if err != nil {
		return err
	}
	if old.Revision == i.Revision {
		old.dateOrigin = ""
		i.dateOrigin = ""
		if old.Date.Format(time.RFC3339Nano) != i.Date.Format(time.RFC3339Nano) {
			return fmt.Errorf("revision reused for a different date")
		}
		old.Date = i.Date
		if len(old.Tags) == 0 {
			old.Tags = tags[:0]
		}
		if !reflect.DeepEqual(old, i.Asset) {
			return fmt.Errorf("revision reused for different metadata")
		}
		needsPreviews := previews != nil && len(outstanding(row)) > 0
		samePayload := payload == "" || payload == attrText(row, "payloadHash")
		if i.CloudRevision != i.Revision || (!needsPreviews && reflect.DeepEqual(row["albums"], albums) && samePayload) {
			return c.checkFormat(ctx)
		}
		// Albums and preview status changes also need a fresh gallery revision.
		i.Revision = revision()
		item.Revision = i.Revision
		data, old, err = galleryData(row, i)
		if err != nil {
			return err
		}
	}
	if old.Revision != i.CloudRevision {
		return fmt.Errorf("gallery revision conflict; refresh cloud")
	}
	if len(row) == 0 {
		row = c.key(i.ID)
		row["cloudTrashed"] = &dt.AttributeValueMemberBOOL{}
		row["kind"] = strAttr("image")
		if isVideo(i.Name) {
			row["kind"] = strAttr("video")
		}
		row["warningCodes"] = &dt.AttributeValueMemberL{Value: []dt.AttributeValue{}}
		thumbs := record{}
		for _, w := range []string{"320", "1280"} {
			thumbs[w] = &dt.AttributeValueMemberM{Value: record{"recipe": numAttr(1), "status": strAttr("pending")}}
		}
		row["thumbnails"] = &dt.AttributeValueMemberM{Value: thumbs}
		row["dateOrigin"] = strAttr("unknown")
		if i.Date.IsZero() {
			row["warningCodes"] = &dt.AttributeValueMemberL{Value: []dt.AttributeValue{strAttr("date_unknown")}}
		} else if slices.ContainsFunc(i.Warnings, unverifiedDate) {
			row["warningCodes"] = &dt.AttributeValueMemberL{Value: []dt.AttributeValue{strAttr("date_unverified")}}
		}
	}
	if i.DateEdited {
		row["dateOrigin"] = strAttr("manual")
	}
	row["albums"] = albums
	if payload != "" {
		row["payloadHash"] = strAttr(payload)
	}
	trash, ok := row["cloudTrashed"].(*dt.AttributeValueMemberBOOL)
	if !ok {
		return fmt.Errorf("missing gallery Trash state")
	}
	state := "LIBRARY#" + c.library + "#ACTIVE"
	if trash.Value {
		state = "LIBRARY#" + c.library + "#TRASH"
	}
	row["data"] = strAttr(data)
	row["revision"] = strAttr(i.Revision)
	row["browsePK"] = strAttr(state)
	row["browseSK"] = strAttr(i.Date.UTC().Format("2006-01-02T15:04:05.000000000Z") + "#" + i.ID)
	if previews != nil {
		if err := previews(row); err != nil {
			return err
		}
	}
	return c.commitGallery(ctx, i, old, row)
}

func (c *AWSCloud) commitGallery(ctx context.Context, i Item, old Asset, row record) error {
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	w := activeWrite(ctx)
	if w == nil || w.Phase != held || w.ID != i.ID || w.Expected != i.CloudRevision {
		return errUnsafeWrite
	}
	w.Revision = i.Revision
	for attempt := 0; attempt < 6; attempt++ {
		control, n, err := c.writeControl(ctx, w)
		if err != nil {
			return err
		}
		row["sequence"] = numAttr(n + 1)
		w.Change = fmt.Sprintf("CHANGE#%020d", n+1)
		w.Request = revision()
		writes := append(c.galleryWrites(i, old, row, control, n, w.Change), c.releaseAction(w))
		if err = w.persist(committing); err != nil {
			return err
		}
		err = c.transact(ctx, w, writes)
		if err == nil {
			return w.persist(committed)
		}
		retry, reason := c.reconcileCommit(ctx, w, err)
		if !retry {
			return reason
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(rand.IntN(20<<attempt)+1) * time.Millisecond):
		}
	}
	return fmt.Errorf("gallery busy; retry migration")
}

func (c *AWSCloud) galleryWrites(i Item, old Asset, row, control record, n uint64, change string) []dt.TransactWriteItem {
	table := aws.String(c.table)
	media := &dt.Put{TableName: table, Item: row, ConditionExpression: aws.String("attribute_not_exists(PK)")}
	if i.CloudRevision != "" {
		media.ConditionExpression = aws.String("#rev = :rev")
		media.ExpressionAttributeNames = map[string]string{"#rev": "revision"}
		media.ExpressionAttributeValues = record{":rev": strAttr(i.CloudRevision)}
	}
	log := c.record(change)
	log["id"] = strAttr(i.ID)
	log["revision"] = strAttr(i.Revision)
	writes := []dt.TransactWriteItem{{Update: &dt.Update{TableName: table, Key: c.record("CONTROL"),
		UpdateExpression:          aws.String("SET #seq = :next"),
		ConditionExpression:       aws.String("#seq = :n AND #state = :ready AND catalogId = :id AND generation = :gen AND schemaVersion = :v"),
		ExpressionAttributeNames:  map[string]string{"#seq": "sequence", "#state": "state"},
		ExpressionAttributeValues: record{":n": numAttr(n), ":next": numAttr(n + 1), ":ready": strAttr("ready"), ":gen": control["generation"], ":id": control["catalogId"], ":v": numAttr(2)}}},
		{Put: media}, {Put: &dt.Put{TableName: table, Item: log, ConditionExpression: aws.String("attribute_not_exists(PK)")}}}
	facet := func(slot, kind, value string) {
		sk := "FACET#" + i.ID + "#" + slot
		if value == "" {
			writes = append(writes, dt.TransactWriteItem{Delete: &dt.Delete{TableName: table, Key: c.record(sk)}})
			return
		}
		encoded := base64.RawURLEncoding.EncodeToString([]byte(value))
		f := c.record(sk)
		f["browsePK"] = strAttr(attrText(row, "browsePK") + "#" + kind + "#" + encoded)
		f["browseSK"] = row["browseSK"]
		writes = append(writes, dt.TransactWriteItem{Put: &dt.Put{TableName: table, Item: f}})
		if kind == "CATEGORY" {
			cat := c.record("CATEGORY#" + encoded)
			cat["label"] = strAttr(value)
			writes = append(writes, dt.TransactWriteItem{Put: &dt.Put{TableName: table, Item: cat}})
		}
	}
	if i.Category != "" || old.Category != "" {
		facet("C", "CATEGORY", strings.TrimSpace(i.Category))
	}
	for index := range max(len(old.Tags), len(i.Tags)) {
		value := ""
		if index < len(i.Tags) {
			value = i.Tags[index]
		}
		facet(fmt.Sprintf("T%02d", index), "TAG", value)
	}
	return writes
}

// A removal duplicates the old revision. Only an immutable non-deletion at
// this sequence and consumption of our exact claim can prove publication.
func (c *AWSCloud) reconcileCommit(ctx context.Context, w *galleryWrite, cause error) (bool, error) {
	read, cancel := context.WithTimeout(context.WithoutCancel(ctx), metadataTimeout)
	defer cancel()
	if _, _, err := c.writeControl(read, w); err != nil {
		return false, errors.Join(cause, err)
	}
	log, err := c.readRecord(read, w.Change)
	if err != nil {
		return false, errors.Join(cause, err)
	}
	lock, err := c.readRecord(read, writePrefix+w.ID)
	if err != nil {
		return false, errors.Join(cause, err)
	}
	current, err := c.readRecord(read, "MEDIA#"+w.ID)
	if err != nil {
		return false, errors.Join(cause, err)
	}
	owner := attrText(lock, "owner")
	if len(lock) > 0 && !validOwner(owner, producerPrefix) && !validOwner(owner, "PURGE#") {
		return false, errors.New("invalid gallery lock during reconciliation")
	}
	if owner != w.Owner {
		if !w.matchesChange(log) {
			return false, cause
		}
		if err = w.persist(committed); err != nil {
			return false, err
		}
		if attrText(current, "revision") != w.Revision {
			return false, errors.New("gallery changed after publication; refresh cloud")
		}
		return false, nil
	}
	var canceled *dt.TransactionCanceledException
	if len(log) == 0 && !errors.As(cause, &canceled) && !rejectedWrite(cause) {
		return false, cause
	}
	if err = w.persist(held); err != nil {
		return false, err
	}
	if len(log) == 0 {
		return false, cause
	}
	if attrText(log, "id") == w.ID || attrText(current, "revision") != w.Expected {
		return false, errors.New("gallery revision conflict; refresh cloud")
	}
	return true, nil
}
