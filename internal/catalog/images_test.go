package catalog

import (
	"bytes"
	"image"
	"image/jpeg"
	"os"
	"slices"
	"testing"

	"github.com/gen2brain/h265/heic"
)

func TestOpenRepairsJPEGWarningAndPreviewsHEIC(t *testing.T) {
	var data bytes.Buffer
	if err := heic.Encode(&data, image.NewRGBA(image.Rect(0, 0, 64, 64))); err != nil {
		t.Fatal(err)
	}
	poster, err := decodePreview(data.Bytes(), "original.jpg")
	if err != nil || poster.Bounds().Size() != image.Pt(64, 64) {
		t.Fatalf("mislabeled gallery HEIC: %v", err)
	}
	opts := Options{Workspace: t.TempDir(), Library: "test"}
	a, err := Open(t.Context(), opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	const path = "original.jpg"
	if err := a.root.WriteFile(path, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	id, size, err := hashReader(t.Context(), bytes.NewReader(data.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	item := Item{Asset: Asset{ID: id, Size: size, Name: path, Title: "Custom", Key: "key"}, Paths: []string{path}, Warnings: []string{"source — Could not embed JPEG title and description.", "other warning"}}
	if err := a.store.Put(item); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	cloud := &fakeCloud{objects: map[string][]byte{"key": data.Bytes()}}
	a, err = Open(t.Context(), opts, cloud)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	got, err := a.store.Get(id)
	if err != nil || got.Name != "original.heic" || got.Title != "Custom" || !got.Dirty || !slices.Equal(got.Warnings, []string{"other warning"}) {
		t.Fatalf("%+v %v header %q", got, err, data.Bytes()[:24])
	}
	const host = "127.0.0.1:8787"
	check := func() {
		t.Helper()
		w := request(a.Handler(host), "GET", "/api/media/"+id, host, "", "", "")
		img, err := jpeg.Decode(w.Body)
		if w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" || err != nil || img.Bounds().Dx() != 64 {
			t.Fatalf("preview %d %v", w.Code, err)
		}
	}
	check()
	b, err := os.ReadFile(a.root.Name() + "/" + path)
	if err != nil || !bytes.Equal(b, data.Bytes()) {
		t.Fatal("original changed", err)
	}
	item.Paths = nil
	item.Migrated = true
	if err := a.store.Put(item); err != nil {
		t.Fatal(err)
	}
	check()
}
