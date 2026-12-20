package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

// The v1 gallery contract fixes the object names, not the encoded dimensions.
type previewSettings struct {
	ThumbnailSize    int `json:"thumbnailSize"`
	ThumbnailQuality int `json:"thumbnailQuality"`
	PreviewSize      int `json:"previewSize"`
	PreviewQuality   int `json:"previewQuality"`
}

func defaultPreviews() previewSettings { return previewSettings{256, 65, 1024, 75} }

func (s previewSettings) validate() error {
	if s.ThumbnailSize < 96 || s.ThumbnailSize > 320 || s.PreviewSize < 400 || s.PreviewSize > 1280 || s.ThumbnailQuality < 1 || s.ThumbnailQuality > 100 || s.PreviewQuality < 1 || s.PreviewQuality > 100 {
		return errors.New("use 96–320 px thumbnails, 400–1280 px previews and quality 1–100")
	}
	return nil
}

type rendition struct{ size, quality int }

func (s previewSettings) forSlot(slot string) rendition {
	if slot == "320" {
		return rendition{s.ThumbnailSize, s.ThumbnailQuality}
	}
	return rendition{s.PreviewSize, s.PreviewQuality}
}
func (r rendition) marker() string {
	return fmt.Sprintf("webp-v2-%d-%d", r.size, r.quality)
}

func (a *App) previewSettingsKey() string {
	o := a.optionsSnapshot()
	return o.Prefix + "/" + o.Library + "/configuration/thumbnails.json"
}

func (a *App) readPreviewSettings(ctx context.Context, c *AWSCloud) (previewSettings, string, error) {
	call, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	out, err := c.s3.GetObject(call, &s3.GetObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(a.previewSettingsKey())})
	if err != nil {
		var api smithy.APIError
		if errors.As(err, &api) && api.ErrorCode() == "NoSuchKey" {
			return defaultPreviews(), "", nil
		}
		return previewSettings{}, "", fmt.Errorf("read configuration/thumbnails.json: %w", err)
	}
	defer func() { _ = out.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(out.Body, 4097))
	if err != nil {
		return previewSettings{}, "", err
	}
	var cfg previewSettings
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if len(data) > 4096 || dec.Decode(&cfg) != nil || dec.Decode(&struct{}{}) != io.EOF || cfg.validate() != nil || aws.ToString(out.ETag) == "" {
		return previewSettings{}, "", errors.New("invalid configuration/thumbnails.json or missing ETag")
	}
	return cfg, *out.ETag, nil
}

func (a *App) previewSettingsHTTP(w http.ResponseWriter, r *http.Request) {
	c, ok := a.cloudClient().(*AWSCloud)
	if !ok || c.version != 2 {
		http.Error(w, "Connect a v2 gallery first", http.StatusConflict)
		return
	}
	var saved previewSettings
	if r.Method == http.MethodPost {
		var body struct {
			Settings previewSettings `json:"settings"`
			ETag     string          `json:"etag"`
		}
		if !decode(w, r, &body) {
			return
		}
		if err := body.Settings.validate(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !a.gate.TryLock() {
			http.Error(w, "Another operation is running", http.StatusConflict)
			return
		}
		defer a.gate.Unlock()
		saved = body.Settings
		data, err := json.Marshal(body.Settings)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		in := &s3.PutObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(a.previewSettingsKey()), Body: bytes.NewReader(data), ContentType: aws.String("application/json")}
		if body.ETag == "" {
			in.IfNoneMatch = aws.String("*")
		} else {
			if len(body.ETag) < 3 || len(body.ETag) > 256 || body.ETag[0] != '"' || body.ETag[len(body.ETag)-1] != '"' || strings.ContainsAny(body.ETag[1:len(body.ETag)-1], "\"*,\r\n") {
				http.Error(w, "Invalid configuration version", http.StatusBadRequest)
				return
			}
			in.IfMatch = aws.String(body.ETag)
		}
		ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
		defer cancel()
		if _, err = c.s3.PutObject(ctx, in); err != nil {
			http.Error(w, "Could not save thumbnail settings. Check S3 permissions and reload before retrying. "+err.Error(), http.StatusConflict)
			return
		}
	}
	cfg, etag, err := a.readPreviewSettings(r.Context(), c)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if r.Method == http.MethodPost && (etag == "" || saved != cfg) {
		http.Error(w, "Stored settings changed. Reload to review the current configuration.", http.StatusConflict)
		return
	}
	writeJSON(w, map[string]any{"settings": cfg, "etag": etag})
}

func (a *App) previewOriginal(ctx context.Context, c *AWSCloud, local Item, asset Asset, p *previewProgress) (image.Image, error) {
	source, err := a.localPreviewSource(ctx, local, asset, p)
	if err != nil {
		return nil, err
	}
	if source == nil {
		return nil, errors.New("restore a verified local original and retry downsampling")
	}
	defer func() { _ = source.Close() }()
	var original image.Image
	err = c.withPreviewSource(ctx, asset, source, p, func(img image.Image, decodeErr error) error {
		original = img
		return decodeErr
	})
	return original, err
}

func (a *App) previewSample(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Settings previewSettings `json:"settings"`
		IDs      []string        `json:"ids"`
	}
	if !decode(w, r, &body) || !selection(w, body.IDs) {
		return
	}
	if len(body.IDs) > 12 || body.Settings.validate() != nil {
		http.Error(w, "Invalid sample or thumbnail settings", http.StatusBadRequest)
		return
	}
	c, ok := a.cloudClient().(*AWSCloud)
	if !ok || c.version != 2 || !a.gate.TryLock() {
		http.Error(w, "Connect a v2 gallery and wait for active jobs to finish", http.StatusConflict)
		return
	}
	defer a.gate.Unlock()
	var count, small, large int
	ctx := r.Context()
	for _, id := range body.IDs {
		if ctx.Err() != nil {
			return
		}
		item, err := a.store.Get(id)
		if err != nil || isVideo(item.Name) || item.Size > 64<<20 {
			continue
		}
		img, err := a.previewOriginal(ctx, c, item, item.Asset, nil)
		if err != nil {
			continue
		}
		grid, _, err := body.Settings.forSlot("320").encode(ctx, img)
		if err != nil {
			continue
		}
		viewer, _, err := body.Settings.forSlot("1280").encode(ctx, img)
		if err != nil {
			continue
		}
		small += len(grid)
		large += len(viewer)
		count++
		if count == 5 {
			break
		}
	}
	if count == 0 {
		http.Error(w, "No readable local photos in the sample. Select photos with verified local copies.", http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]int{"count": count, "thumbnail": small, "preview": large})
}
