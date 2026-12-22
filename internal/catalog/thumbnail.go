package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/HugoSmits86/nativewebp"
	"github.com/aws/aws-sdk-go-v2/aws"
	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/briandeitte/photo-copy/internal/media"
	"github.com/disintegration/imaging"
	"github.com/gen2brain/h265/heic"
	encoder "github.com/gen2brain/webp"
	"golang.org/x/image/webp"
)

var errPosterTool = errors.New("install FFmpeg on the host PATH for video posters")

func decodePreview(data []byte, name string) (image.Image, error) {
	source := func() io.Reader { return bytes.NewReader(data) }
	if media.ImageName("image.jpg", source()) == "image.heic" || strings.HasSuffix(strings.ToLower(name), ".heic") {
		return heic.Decode(source(), heic.Options{AutoRotate: true, FrameSizeLimit: 50_000_000, Threads: 2})
	}
	cfg, _, err := image.DecodeConfig(source())
	if err != nil {
		return nil, err
	}
	if cfg.Height <= 0 || cfg.Width <= 0 || cfg.Width > 50_000_000/cfg.Height {
		return nil, fmt.Errorf("invalid or oversized image dimensions")
	}
	return imaging.Decode(source(), imaging.AutoOrientation(true))
}

// Use a seekable file for movies with an index at the end. Restrict input to
// supported movie containers so a playlist cannot direct FFmpeg to other URLs.
func videoPoster(ctx context.Context, f *os.File) (image.Image, error) {
	tool, err := hostTool("ffmpeg")
	if err != nil {
		return nil, errPosterTool
	}
	for _, second := range []string{"1", "0"} {
		cmd := exec.CommandContext(ctx, tool, "-nostdin", "-v", "error",
			"-protocol_whitelist", "file",
			"-format_whitelist", "mov,mp4,m4a,3gp,3g2,mj2,avi,matroska,webm",
			"-i", f.Name(), "-ss", second, "-frames:v", "1",
			"-vf", "scale='min(1280,iw)':'min(1280,ih)':force_original_aspect_ratio=decrease",
			"-f", "image2pipe", "-c:v", "png", "pipe:1")
		data, runErr := cmd.Output()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if runErr == nil && len(data) > 0 {
			return png.Decode(bytes.NewReader(data))
		}
	}
	return nil, errors.New("FFmpeg could not decode a video poster")
}

func verifyLosslessPreview(buf *bytes.Buffer, scaled image.Image) error {
	// A valid VP8L header can still precede an unreadable Huffman tree.
	decoded, err := webp.Decode(bytes.NewReader(buf.Bytes()))
	if err != nil {
		buf.Reset()
		if err = encoder.Encode(buf, scaled, encoder.Options{Lossless: true}); err != nil {
			return err
		}
		decoded, err = webp.Decode(bytes.NewReader(buf.Bytes()))
		if err != nil {
			return fmt.Errorf("verify encoded WebP: %w", err)
		}
	}
	bounds := decoded.Bounds()
	if bounds != scaled.Bounds() {
		return errors.New("invalid encoded WebP dimensions")
	}
	return nil
}

func previewKey(a Asset, width string) string {
	return strings.TrimSuffix(a.Key, "/media/"+a.ID) + "/thumbnails/v1/" + a.ID + "/" + width + ".webp"
}

func (r rendition) encode(ctx context.Context, img image.Image) ([]byte, image.Rectangle, error) {
	scaled := imaging.Fit(img, r.size, r.size, imaging.Linear)
	if err := ctx.Err(); err != nil {
		return nil, image.Rectangle{}, err
	}
	var buf bytes.Buffer
	if r.quality == 100 {
		if err := nativewebp.Encode(&buf, scaled, nil); err != nil {
			return nil, image.Rectangle{}, err
		}
		if err := verifyLosslessPreview(&buf, scaled); err != nil {
			return nil, image.Rectangle{}, err
		}
	} else {
		if err := encoder.Encode(&buf, scaled, encoder.Options{Quality: r.quality}); err != nil {
			return nil, image.Rectangle{}, err
		}
		check, err := webp.Decode(bytes.NewReader(buf.Bytes()))
		if err != nil || check.Bounds() != scaled.Bounds() {
			return nil, image.Rectangle{}, errors.New("invalid compressed WebP")
		}
	}
	return buf.Bytes(), scaled.Bounds(), ctx.Err()
}

func (c *AWSCloud) putPreview(ctx context.Context, id string, in *s3.PutObjectInput) error {
	// Encoding can take long enough for a gallery edit to change the revision.
	if _, err := c.checkWrite(ctx, id); err != nil {
		return err
	}
	if err := c.startObjectWrite(ctx); err != nil {
		return err
	}
	_, err := c.s3.PutObject(ctx, in, noWriteRetry)
	return c.endObjectWrite(ctx, err)
}

func (c *AWSCloud) publishPreview(ctx context.Context, a Asset, img image.Image, width string, progress *previewProgress, target rendition) (record, error) {
	progress.step("Encoding %d px WebP", target.size)
	data, bounds, err := target.encode(ctx, img)
	if err != nil {
		return nil, err
	}
	key := previewKey(a, width)
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	progress.step("Uploading %d px WebP to S3 (%d × %d, %d bytes)", target.size, bounds.Dx(), bounds.Dy(), len(data))
	err = c.putPreview(ctx, a.ID, &s3.PutObjectInput{
		Bucket: aws.String(c.bucket), Key: aws.String(key), Body: bytes.NewReader(data),
		ContentType: aws.String("image/webp"), IfNoneMatch: aws.String("*"),
		Metadata: map[string]string{"sha256": digest},
	})
	if err != nil {
		var api smithy.APIError
		if errors.Is(err, errUnsafeWrite) || !errors.As(err, &api) || (api.ErrorCode() != "PreconditionFailed" && api.ErrorCode() != "ConditionalRequestConflict") {
			return nil, err
		}
	}
	// A lost response or interrupted catalog save can leave an object at this key.
	// Only identical bytes may be adopted. Never overwrite a different recipe.
	progress.step("Verifying %d px WebP in S3", target.size)
	if err = c.Verify(ctx, Asset{Key: key, ID: digest, Size: int64(len(data))}); err != nil {
		return nil, err
	}
	progress.step("Verified %d px WebP", target.size)
	return record{"compression": strAttr(target.marker()), "recipe": numAttr(1), "status": strAttr("ready"), "width": numAttr(uint64(bounds.Dx())), "height": numAttr(uint64(bounds.Dy())), "sha256": strAttr(digest)}, nil
}

func outstanding(row record) []string {
	thumbs, _ := row["thumbnails"].(*dt.AttributeValueMemberM)
	var widths []string
	for _, width := range []string{"320", "1280"} {
		if thumbs != nil && thumbs.Value[width] != nil {
			entry, ok := thumbs.Value[width].(*dt.AttributeValueMemberM)
			if !ok {
				continue
			}
			recipe, err := attrNumber(entry.Value, "recipe")
			if err != nil || recipe != 1 {
				continue
			}
			status := attrText(entry.Value, "status")
			retry, _ := entry.Value["retryable"].(*dt.AttributeValueMemberBOOL)
			retryable := status == "error" && retry != nil && retry.Value
			if status != "pending" && !retryable {
				continue
			}
		}
		widths = append(widths, width)
	}
	return widths
}

func (c *AWSCloud) renderPreviews(ctx context.Context, row record, asset Asset, img image.Image, decodeErr error, progress *previewProgress, settings previewSettings) error {
	widths := outstanding(row)
	if len(widths) == 0 {
		return nil
	}
	thumbs, ok := row["thumbnails"].(*dt.AttributeValueMemberM)
	if !ok {
		if row["thumbnails"] != nil {
			return errors.New("invalid thumbnail map")
		}
		thumbs = &dt.AttributeValueMemberM{Value: record{}}
		row["thumbnails"] = thumbs
	}

	var failures []error
	for _, width := range widths {
		if err := ctx.Err(); err != nil {
			return err
		}
		var result record
		err := decodeErr
		code := "unsupported_media"
		if errors.Is(err, errPosterTool) {
			code = "poster_tool_missing"
		}
		if err == nil {
			result, err = c.publishPreview(ctx, asset, img, width, progress, settings.forSlot(width))
			code = "preview_publish_failed"
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%spx: %w", width, err))
			if errors.Is(err, errUnsafeWrite) || ctx.Err() != nil {
				return errors.Join(failures...)
			}
			result = record{"recipe": numAttr(1), "status": strAttr("error"), "code": strAttr(code), "retryable": &dt.AttributeValueMemberBOOL{Value: true}}
		}
		thumbs.Value[width] = &dt.AttributeValueMemberM{Value: result}
	}
	return errors.Join(failures...)
}
