package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"reflect"

	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Remote originals and video inputs use a private, seekable copy. Never pass
// a workspace path to a subprocess outside the pinned root.
func (c *AWSCloud) generatePreviews(ctx context.Context, row record, asset Asset, local *os.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if asset.Size <= 0 || asset.Size == math.MaxInt64 {
		return errors.New("invalid preview source size")
	}
	video := isVideo(asset.Name)
	if video {
		if _, err := hostTool("ffmpeg"); err != nil {
			return c.renderPreviews(ctx, row, asset, nil, errPosterTool)
		}
	} else if asset.Size > 64<<20 {
		return c.renderPreviews(ctx, row, asset, nil, errors.New("image exceeds 64 MiB preview limit"))
	}
	var source io.Reader
	if local == nil {
		remote, err := c.Read(ctx, asset, "")
		if err != nil {
			return err
		}
		defer func() { _ = remote.Body.Close() }()
		if remote.Length > 0 && remote.Length != asset.Size {
			return errors.New("remote preview source size mismatch")
		}
		source = remote.Body
	} else {
		source = io.NewSectionReader(local, 0, asset.Size)
	}
	// Decode only the snapshot that was hashed, even if the original changes during upload.
	var buf bytes.Buffer
	var snapshot io.Writer = &buf
	var tmp *os.File
	if video {
		var err error
		tmp, err = os.CreateTemp("", "photo-copy-preview-*")
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(tmp.Name()) }()
		defer func() { _ = tmp.Close() }()
		snapshot = tmp
	}
	id, n, err := hashReader(ctx, io.TeeReader(io.LimitReader(source, asset.Size+1), snapshot))
	if err != nil {
		return err
	}
	if n != asset.Size || id != asset.ID {
		return errors.New("preview source failed verification")
	}
	if video {
		img, err := videoPoster(ctx, tmp)
		return c.renderPreviews(ctx, row, asset, img, err)
	}
	img, err := decodePreview(buf.Bytes(), asset.Name)
	return c.renderPreviews(ctx, row, asset, img, err)
}

// BackfillPreviews retries incomplete v2 renditions without migrating originals or local edits.
func (a *App) BackfillPreviews() error {
	c, ok := a.cloudClient().(*AWSCloud)
	if !ok || c.version != 2 {
		return errors.New("gallery previews require a connected v2 catalog")
	}
	return a.startCatalogJob("Backfill gallery previews", func(ctx context.Context) error {
		if err := c.ValidateCatalog(ctx); err != nil {
			return err
		}
		done, failed, skipped := 0, 0, 0
		log := a.activityLogger()
		err := c.listRecords(ctx, func(asset Asset, row record) error {
			if !a.validAsset(asset) || asset.Size == 0 {
				return errors.New("invalid gallery asset")
			}
			if len(outstanding(row)) == 0 {
				skipped++
				return nil
			}
			if err := a.backfillOne(ctx, c, asset, row); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				log.Error("[catalog] Preview failed for %s: %v", asset.Name, err)
				failed++
			} else {
				done++
			}
			a.progress(done+failed, 0)
			return ctx.Err()
		})
		if err != nil {
			return err
		}
		a.progress(done+failed, done+failed)
		summary := fmt.Sprintf("%d completed, %d skipped, %d incomplete", done, skipped, failed)
		a.jobMu.Lock()
		a.job.Detail = summary
		a.jobMu.Unlock()
		log.Info("[catalog] Gallery previews: %s", summary)
		if failed > 0 {
			return fmt.Errorf("%d items have incomplete previews. Check Activity and retry backfill", failed)
		}
		return ctx.Err()
	})
}

func (a *App) backfillOne(ctx context.Context, c *AWSCloud, asset Asset, row record) error {
	local, err := a.store.Get(asset.ID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var source *os.File
	for _, path := range local.Paths {
		if err = ctx.Err(); err != nil {
			return err
		}
		f, openErr := a.root.Open(path)
		if openErr != nil {
			continue
		}
		id, n, hashErr := hashReader(ctx, f)
		if hashErr == nil && id == asset.ID && n == asset.Size {
			source = f
			defer func() { _ = f.Close() }()
			break
		}
		_ = f.Close()
	}
	before := row["thumbnails"]
	if m, ok := before.(*dt.AttributeValueMemberM); ok {
		before = &dt.AttributeValueMemberM{Value: maps.Clone(m.Value)}
	}
	previewErr := c.generatePreviews(ctx, row, asset, source)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if reflect.DeepEqual(before, row["thumbnails"]) {
		return previewErr
	}
	// Change only the revision inside the portable JSON. Keep unknown fields,
	// numeric precision, cloud Trash, memberships and all facet rows intact.
	var fields map[string]json.RawMessage
	if err = json.Unmarshal([]byte(attrText(row, "data")), &fields); err != nil {
		return err
	}
	next := revision()
	fields["revision"], err = json.Marshal(next)
	if err != nil {
		return err
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	row["revision"] = strAttr(next)
	row["data"] = strAttr(string(data))
	change := Item{Asset: Asset{ID: asset.ID, Revision: next}, CloudRevision: asset.Revision}
	if err = c.commitGallery(ctx, change, Asset{}, row); err != nil {
		return err
	}
	if local.CloudRevision == asset.Revision {
		local.CloudRevision = next
		if local.Revision == asset.Revision {
			local.Revision = next
		}
		if err = a.store.Put(local); err != nil {
			return err
		}
	}
	return previewErr
}
