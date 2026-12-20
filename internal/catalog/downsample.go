package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/disintegration/imaging"
	encoder "github.com/gen2brain/webp"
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
			reduction, err := a.downsampleOne(ctx, c, local, progress)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			saved += reduction
			switch {
			case err != nil:
				failed++
				a.activityLogger().Error("[catalog] Downsampling %q failed: %v", local.Name, err)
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

func (a *App) downsampleOne(ctx context.Context, c *AWSCloud, local Item, p *previewProgress) (int64, error) {
	if !local.Migrated {
		return 0, nil
	}
	row, err := c.readRecord(ctx, "MEDIA#"+local.ID)
	if err != nil {
		return 0, err
	}
	var asset Asset
	if json.Unmarshal([]byte(attrText(row, "data")), &asset) != nil || asset.ID != local.ID || !a.validAsset(asset) || asset.Revision != attrText(row, "revision") {
		return 0, errors.New("invalid gallery asset")
	}
	thumbs, ok := row["thumbnails"].(*dt.AttributeValueMemberM)
	if !ok {
		return 0, nil
	}
	var saved int64
	var previewErr error
	var original image.Image
	rebuild := func(w, h int) (image.Image, error) {
		if original == nil {
			p.step("Unreadable WebP · rebuilding from verified original")
			source, err := a.localPreviewSource(ctx, local, asset, p)
			if err != nil {
				return nil, err
			}
			if source == nil {
				return nil, errors.New("restore a verified local original and retry downsampling")
			}
			defer func() { _ = source.Close() }()
			err = c.withPreviewSource(ctx, asset, source, p, func(img image.Image, decodeErr error) error {
				original = img
				return decodeErr
			})
			if err != nil {
				return nil, err
			}
		}
		// Repeat the square fit to avoid rounding the shorter edge twice.
		limit := max(w, h)
		scaled := imaging.Fit(original, limit, limit, imaging.Linear)
		if scaled.Bounds() != image.Rect(0, 0, w, h) {
			return nil, errors.New("rebuilt preview dimensions differ")
		}
		return scaled, nil
	}
	for _, width := range []string{"320", "1280"} {
		entry, ok := thumbs.Value[width].(*dt.AttributeValueMemberM)
		if !ok || attrText(entry.Value, "status") != "ready" || entry.Value["compression"] != nil {
			continue
		}
		recipe, err := attrNumber(entry.Value, "recipe")
		if err != nil || recipe != 1 {
			continue
		}
		p.step("Checking %s px WebP", width)
		key := previewKey(asset, width)
		reduction, err := c.compressPreview(ctx, key, width, entry.Value, rebuild)
		if err != nil {
			previewErr = fmt.Errorf("%s px: %w", width, err)
			break
		}
		saved += reduction
	}
	if saved == 0 || ctx.Err() != nil {
		return 0, previewErr
	}
	if err := a.savePreviewChanges(ctx, c, asset, row, local, p); err != nil {
		return 0, errors.Join(previewErr, err)
	}
	return saved, previewErr
}

const previewCompression = "lossy-webp-v1"

func (c *AWSCloud) compressPreview(ctx context.Context, key, width string, entry record, rebuild func(int, int) (image.Image, error)) (int64, error) {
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
	if err != nil || wErr != nil || hErr != nil || w > 1280 || h > 1280 || int(w) != cfg.Width || int(h) != cfg.Height || !validID(source) {
		return 0, errors.New("invalid preview")
	}
	// S3 and DynamoDB cannot be updated atomically. A retry after a lost
	// response must recognize our verified replacement without encoding it again.
	if digest != source {
		meta := out.Metadata
		if meta["compression"] != previewCompression || meta["source"] != source || meta["sha256"] != digest {
			return 0, errors.New("preview checksum mismatch")
		}
		size, err := strconv.ParseInt(meta["source-size"], 10, 64)
		if err != nil || size <= int64(len(data)) || size > limit {
			return 0, errors.New("invalid preview source size")
		}
		entry["sha256"] = strAttr(digest)
		entry["compression"] = strAttr(previewCompression)
		return size - int64(len(data)), nil
	}
	if aws.ToString(out.ETag) == "" {
		return 0, errors.New("missing preview ETag")
	}
	img, decodeErr := webp.Decode(bytes.NewReader(data))
	if decodeErr != nil {
		img, err = rebuild(cfg.Width, cfg.Height)
		if err != nil {
			return 0, fmt.Errorf("%v · repair failed: %w", decodeErr, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	quality := 75
	if width == "1280" {
		quality = 80
	}
	var buf bytes.Buffer
	if err = encoder.Encode(&buf, img, encoder.Options{Quality: quality}); err != nil {
		return 0, err
	}
	if buf.Len() >= len(data) {
		if decodeErr != nil {
			return 0, fmt.Errorf("%w · rebuilt preview would not reduce storage", decodeErr)
		}
		return 0, nil
	}
	check, err := webp.Decode(bytes.NewReader(buf.Bytes()))
	if err != nil || check.Bounds() != img.Bounds() {
		return 0, errors.New("invalid compressed WebP")
	}
	digest = fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))
	_, err = c.s3.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(c.bucket), Key: aws.String(key), Body: bytes.NewReader(buf.Bytes()), IfMatch: out.ETag, ContentType: aws.String("image/webp"),
		Metadata: map[string]string{"compression": previewCompression, "source": source, "sha256": digest, "source-size": strconv.Itoa(len(data))},
	})
	if err != nil {
		return 0, err
	}
	if err = c.Verify(ctx, Asset{Key: key, ID: digest, Size: int64(buf.Len())}); err != nil {
		return 0, err
	}
	entry["sha256"] = strAttr(digest)
	entry["compression"] = strAttr(previewCompression)
	return int64(len(data) - buf.Len()), nil
}
