package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"maps"
	"math"
	"os"
	"reflect"
	"strings"
	"time"

	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Backfill runs on one job goroutine. Migration shares the preview pipeline
// without opting into its per-step activity log.
type previewProgress struct {
	app  *App
	item int
	name string
}

func (p *previewProgress) step(format string, args ...any) {
	if p == nil {
		return
	}
	message := fmt.Sprintf(format, args...)
	step := message
	p.app.jobMu.Lock()
	if p.item > 0 {
		p.app.job.CurrentFile = p.name
		p.app.job.FileStep = step
		message = fmt.Sprintf("Item %d %q · %s", p.item, p.name, step)
	} else {
		p.app.job.Phase = step
		p.app.job.CurrentFile, p.app.job.FileStep = "", ""
	}
	p.app.job.LastProgress = time.Now().Unix()
	p.app.jobMu.Unlock()
	p.app.activityLogger().Info("[catalog] %s", message)
}

type previewReader struct {
	io.Reader
	progress    *previewProgress
	read, total int64
}

func (r *previewReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	before := r.read
	r.read += int64(n)
	const interval = 64 << 20
	if r.read < r.total && before/interval != r.read/interval {
		r.progress.step("Downloading from S3 · %d of %d MiB", r.read>>20, ((r.total-1)>>20)+1)
	}
	return n, err
}

func (c *AWSCloud) generatePreviews(ctx context.Context, row record, asset Asset, local *os.File, progress *previewProgress, settings previewSettings) error {
	return c.withPreviewSource(ctx, asset, local, progress, func(img image.Image, err error) error {
		return c.renderPreviews(ctx, row, asset, img, err, progress, settings)
	})
}

// Remote originals and video inputs use a private, seekable copy. Never pass
// a workspace path to a subprocess outside the pinned root.
func (c *AWSCloud) withPreviewSource(ctx context.Context, asset Asset, local *os.File, progress *previewProgress, render func(image.Image, error) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if asset.Size <= 0 || asset.Size == math.MaxInt64 {
		return errors.New("invalid preview source size")
	}
	video := isVideo(asset.Name)
	if video {
		if _, err := hostTool("ffmpeg"); err != nil {
			return render(nil, errPosterTool)
		}
	} else if asset.Size > 64<<20 {
		return render(nil, errors.New("image exceeds 64 MiB preview limit"))
	}
	var source io.Reader
	if local == nil {
		progress.step("Downloading and verifying original from S3 (%d bytes)", asset.Size)
		remote, err := c.Read(ctx, asset, "")
		if err != nil {
			return err
		}
		defer func() { _ = remote.Body.Close() }()
		if remote.Length > 0 && remote.Length != asset.Size {
			return errors.New("remote preview source size mismatch")
		}
		source = remote.Body
		if progress != nil && asset.Size > 64<<20 {
			source = &previewReader{Reader: source, progress: progress, total: asset.Size}
		}
	} else {
		progress.step("Reading verified local original (%d bytes)", asset.Size)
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
		progress.step("Extracting video poster with FFmpeg")
		return render(videoPoster(ctx, tmp))
	}
	progress.step("Decoding image")
	return render(decodePreview(buf.Bytes(), asset.Name))
}

// BackfillPreviews retries incomplete v2 renditions without migrating originals or local edits.
func (a *App) BackfillPreviews() error {
	c, ok := a.cloudClient().(*AWSCloud)
	if !ok || c.version != 2 {
		return errors.New("gallery previews require a connected v2 catalog")
	}
	return a.startCatalogJob("Backfill gallery previews", func(ctx context.Context) error {
		progress := &previewProgress{app: a}
		log := a.activityLogger()
		progress.step("Validating DynamoDB gallery catalog")
		if err := c.ValidateCatalog(ctx); err != nil {
			log.Error("[catalog] Gallery validation failed: %v", err)
			return err
		}
		settings, _, err := a.readPreviewSettings(ctx, c)
		if err != nil {
			return err
		}
		batch := log.Batch("[catalog] Gallery previews", 0)
		progress.step("Scanning gallery for missing or retryable previews")
		err = c.listRecords(ctx, func(asset Asset, row record) error {
			if !a.validAsset(asset) || asset.Size == 0 {
				return errors.New("invalid gallery asset")
			}
			widths := outstanding(row)
			batch.Begin(asset.Name)
			progress.item = batch.Done() + 1
			progress.name = asset.Name
			if len(widths) == 0 {
				batch.Skip()
				progress.step("No previews to retry · %d skipped so far", batch.Skipped)
				return nil
			}
			progress.step("Preparing %s px", strings.Join(widths, " and "))
			err := a.backfillOne(ctx, c, asset, row, progress, settings)
			if err != nil {
				if ctx.Err() != nil && !errors.Is(err, errUnsafeWrite) {
					batch.End(ctx.Err())
					return ctx.Err()
				}
				batch.Fail()
				log.Error("[catalog] Item %d %q · Preview failed: %s", progress.item, asset.Name, strings.ReplaceAll(err.Error(), "\n", " | "))
				if ctx.Err() != nil {
					return errors.Join(err, ctx.Err())
				}
			} else {
				batch.End(nil)
				progress.step("Previews ready · %d completed, %d skipped, %d incomplete", batch.Succeeded, batch.Skipped, batch.Failed)
			}
			return ctx.Err()
		})
		if err != nil {
			if ctx.Err() == nil {
				log.Error("[catalog] Gallery scan failed: %v", err)
			}
			return err
		}
		batch.CompleteStream()
		a.progress(batch.Done(), batch.Total)
		summary := fmt.Sprintf("%d completed, %d skipped, %d incomplete", batch.Succeeded, batch.Skipped, batch.Failed)
		a.jobMu.Lock()
		a.job.Detail = summary
		a.jobMu.Unlock()
		log.Info("[catalog] Gallery previews: %s", summary)
		if batch.Failed > 0 {
			return fmt.Errorf("%d items have incomplete previews. Check Activity and retry backfill", batch.Failed)
		}
		return ctx.Err()
	})
}

func (a *App) localPreviewSource(ctx context.Context, local Item, asset Asset, progress *previewProgress) (*os.File, error) {
	for index, path := range local.Paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		progress.step("Checking local copy %d of %d", index+1, len(local.Paths))
		f, openErr := a.root.Open(path)
		if openErr != nil {
			continue
		}
		id, n, hashErr := hashReader(ctx, f)
		if hashErr == nil && id == asset.ID && n == asset.Size {
			return f, nil
		}
		_ = f.Close()
	}
	return nil, ctx.Err()
}

// A listing or local checkpoint identifies a candidate only. Base every repair
// on the current MEDIA record read under the producer claim.
func (a *App) previewTarget(ctx context.Context, c *AWSCloud, id string) (Asset, record, error) {
	row, err := c.checkWrite(ctx, id)
	if err != nil {
		return Asset{}, nil, err
	}
	var asset Asset
	if json.Unmarshal([]byte(attrText(row, "data")), &asset) != nil || asset.ID != id ||
		!a.validAsset(asset) || asset.Size == 0 || asset.Revision != attrText(row, "revision") {
		return Asset{}, nil, errors.New("invalid gallery asset")
	}
	return asset, row, nil
}

func (a *App) backfillOne(ctx context.Context, c *AWSCloud, asset Asset, row record, progress *previewProgress, settings previewSettings) (err error) {
	if asset.Revision == "" || asset.Revision != attrText(row, "revision") {
		return errors.New("invalid gallery revision")
	}
	ctx, err = c.beginWrite(ctx, a.store, asset.ID, asset.Revision, "backfill")
	if err != nil {
		return err
	}
	defer func() { err = c.finishWrite(ctx, err) }()
	asset, row, err = a.previewTarget(ctx, c, asset.ID)
	if err != nil || len(outstanding(row)) == 0 {
		return err
	}
	local, err := a.store.Get(asset.ID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	source, err := a.localPreviewSource(ctx, local, asset, progress)
	if err != nil {
		return err
	}
	if source != nil {
		defer func() { _ = source.Close() }()
	}
	before := row["thumbnails"]
	if m, ok := before.(*dt.AttributeValueMemberM); ok {
		before = &dt.AttributeValueMemberM{Value: maps.Clone(m.Value)}
	}
	previewErr := c.generatePreviews(ctx, row, asset, source, progress, settings)
	if errors.Is(previewErr, errUnsafeWrite) || ctx.Err() != nil {
		return errors.Join(previewErr, ctx.Err())
	}
	if reflect.DeepEqual(before, row["thumbnails"]) {
		return previewErr
	}
	if err = a.savePreviewChanges(ctx, c, asset, row, local, progress); err != nil {
		return err
	}
	return previewErr
}

func (a *App) savePreviewChanges(ctx context.Context, c *AWSCloud, asset Asset, row record, local Item, progress *previewProgress) error {
	// Change only the revision inside the portable JSON. Keep unknown fields,
	// numeric precision, cloud Trash, memberships and all facet rows intact.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(attrText(row, "data")), &fields); err != nil {
		return err
	}
	next := revision()
	var err error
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
	progress.step("Saving preview status to DynamoDB")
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
	return nil
}
