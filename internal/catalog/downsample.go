package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"io"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"golang.org/x/image/webp"
)

func (a *App) downsamplePreviews(ids []string) error {
	c, ok := a.cloudClient().(*AWSCloud)
	if !ok || c.version != 2 {
		return errors.New("downsampling requires a connected v2 catalog")
	}
	return a.startCatalogJob("Downsample thumbnails", func(ctx context.Context) error {
		if err := c.ValidateCatalog(ctx); err != nil {
			return err
		}
		settings, _, err := a.readPreviewSettings(ctx, c)
		if err != nil {
			return err
		}
		progress := &previewProgress{app: a}
		var changed, skipped, failed int
		var saved int64
		a.progress(0, len(ids))
		for index, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			local, err := a.store.Get(id)
			if err != nil {
				return err
			}
			progress.item = index + 1
			progress.name = local.Name
			reduction, err := a.downsampleOne(ctx, c, local, progress, settings)
			if err != nil && (ctx.Err() == nil || errors.Is(err, errUnsafeWrite)) {
				a.activityLogger().Error("[catalog] Downsampling %q failed: %v", local.Name, err)
			}
			if ctx.Err() != nil {
				return errors.Join(err, ctx.Err())
			}
			saved += reduction
			switch {
			case err != nil:
				failed++
			case reduction > 0:
				changed++
			default:
				skipped++
			}
			a.progress(index+1, len(ids))
		}
		summary := fmt.Sprintf("%d reduced, %d skipped, %d failed · current previews reduced by %.2f MiB (retained versions excluded)", changed, skipped, failed, float64(saved)/(1<<20))
		progress.item = 0
		progress.step("%s", summary)
		a.jobMu.Lock()
		a.job.Detail = summary
		a.jobMu.Unlock()
		if failed > 0 {
			return fmt.Errorf("%d items failed. Check Activity and retry downsampling", failed)
		}
		return nil
	})
}

func (a *App) downsampleOne(ctx context.Context, c *AWSCloud, local Item, p *previewProgress, settings previewSettings) (saved int64, err error) {
	if !local.Migrated {
		return 0, nil
	}
	if local.CloudRevision == "" {
		return 0, errors.New("missing cloud revision, refresh cloud")
	}
	ctx, err = c.beginWrite(ctx, a.store, local.ID, local.CloudRevision, "downsample")
	if err != nil {
		return 0, err
	}
	defer func() { err = c.finishWrite(ctx, err) }()
	asset, row, err := a.previewTarget(ctx, c, local.ID)
	if err != nil {
		return 0, err
	}
	thumbs, ok := row["thumbnails"].(*dt.AttributeValueMemberM)
	if !ok {
		return 0, nil
	}
	var previewErr error
	var original image.Image
	rebuild := func() (image.Image, error) {
		if original == nil {
			p.step("Rebuilding from verified original")
			var err error
			original, err = a.previewOriginal(ctx, c, local, asset, p)
			if err != nil {
				return nil, err
			}
		}
		return original, nil
	}
	for _, width := range []string{"320", "1280"} {
		entry, ok := thumbs.Value[width].(*dt.AttributeValueMemberM)
		target := settings.forSlot(width)
		if !ok || attrText(entry.Value, "status") != "ready" {
			continue
		}
		marker := attrText(entry.Value, "compression")
		if marker == target.marker() || (marker == previewCompression && (target == (rendition{320, 75}) || target == (rendition{1280, 80}))) {
			continue
		}
		if marker != "" && marker != previewCompression && !strings.HasPrefix(marker, "webp-v2-") {
			continue
		}
		recipe, err := attrNumber(entry.Value, "recipe")
		if err != nil || recipe != 1 {
			continue
		}
		p.step("Checking %s px WebP for %d px at quality %d", width, target.size, target.quality)
		reduction, err := c.compressPreview(ctx, asset, width, target, entry.Value, rebuild)
		if err != nil {
			previewErr = fmt.Errorf("%s px: %w", width, err)
			break
		}
		saved += reduction
	}
	if saved == 0 || errors.Is(previewErr, errUnsafeWrite) || ctx.Err() != nil {
		return 0, errors.Join(previewErr, ctx.Err())
	}
	if err := a.savePreviewChanges(ctx, c, asset, row, local, p); err != nil {
		return 0, errors.Join(previewErr, err)
	}
	return saved, previewErr
}

const previewCompression = "lossy-webp-v1"

func (c *AWSCloud) compressPreview(ctx context.Context, asset Asset, width string, target rendition, entry record, rebuild func() (image.Image, error)) (int64, error) {
	key := previewKey(asset, width)
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(key)})
	if err != nil {
		return 0, err
	}
	defer func() { _ = out.Body.Close() }()
	const limit = 12 << 20
	data, err := io.ReadAll(io.LimitReader(out.Body, limit+1))
	if err != nil {
		return 0, err
	}
	if len(data) > limit {
		return 0, errors.New("oversized preview")
	}
	source := attrText(entry, "sha256")
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	w, wErr := attrNumber(entry, "width")
	h, hErr := attrNumber(entry, "height")
	cfg, err := webp.DecodeConfig(bytes.NewReader(data))
	if err != nil || wErr != nil || hErr != nil || w > 1280 || h > 1280 || cfg.Width > 1280 || cfg.Height > 1280 || !validID(source) {
		return 0, errors.New("invalid preview")
	}
	// S3 and DynamoDB cannot be updated atomically. A retry after a lost
	// response must recognize our verified replacement without encoding it again.
	if digest != source {
		meta := out.Metadata
		if (meta["compression"] != previewCompression && !strings.HasPrefix(meta["compression"], "webp-v2-")) || meta["source"] != source || meta["sha256"] != digest {
			return 0, errors.New("preview checksum mismatch")
		}
		size, err := strconv.ParseInt(meta["source-size"], 10, 64)
		if err != nil || size <= int64(len(data)) || size > limit {
			return 0, errors.New("invalid preview source size")
		}
		entry["sha256"] = strAttr(digest)
		entry["compression"] = strAttr(meta["compression"])
		entry["width"] = numAttr(uint64(cfg.Width))
		entry["height"] = numAttr(uint64(cfg.Height))
		return size - int64(len(data)), nil
	}
	if int(w) != cfg.Width || int(h) != cfg.Height {
		return 0, errors.New("invalid preview dimensions")
	}
	if aws.ToString(out.ETag) == "" {
		return 0, errors.New("missing preview ETag")
	}
	img, decodeErr := webp.Decode(bytes.NewReader(data))
	marker := attrText(entry, "compression")
	if decodeErr != nil || (marker != "" && !strings.HasSuffix(marker, "-100")) {
		img, err = rebuild()
		if err != nil {
			return 0, errors.Join(decodeErr, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	encoded, bounds, err := target.encode(ctx, img)
	if err != nil {
		return 0, err
	}
	if len(encoded) >= len(data) {
		if decodeErr != nil {
			return 0, fmt.Errorf("%w · rebuilt preview would not reduce storage", decodeErr)
		}
		return 0, nil
	}
	digest = fmt.Sprintf("%x", sha256.Sum256(encoded))
	err = c.putPreview(ctx, asset.ID, &s3.PutObjectInput{
		Bucket: aws.String(c.bucket), Key: aws.String(key), Body: bytes.NewReader(encoded), IfMatch: out.ETag, ContentType: aws.String("image/webp"),
		Metadata: map[string]string{"compression": target.marker(), "source": source, "sha256": digest, "source-size": strconv.Itoa(len(data))},
	})
	if err != nil {
		return 0, err
	}
	if err = c.Verify(ctx, Asset{Key: key, ID: digest, Size: int64(len(encoded))}); err != nil {
		return 0, err
	}
	entry["sha256"] = strAttr(digest)
	entry["compression"] = strAttr(target.marker())
	entry["width"] = numAttr(uint64(bounds.Dx()))
	entry["height"] = numAttr(uint64(bounds.Dy()))
	return int64(len(data) - len(encoded)), nil
}
