package google

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/briandeitte/photo-copy/internal/logging"
	"github.com/briandeitte/photo-copy/internal/transfer"
)

func createTestZip(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	zipPath := filepath.Join(dir, "takeout.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for name, content := range files {
		fw, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return zipPath
}

func TestImportTakeout_ExtractsMediaOnly(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Trip/photo1.jpg":               "jpegdata",
		"Google Photos/Trip/photo1.jpg.json":          `{"title":"photo1"}`,
		"Google Photos/Trip/video.mp4":                "mp4data",
		"Google Photos/Trip/metadata.json":            `{"albums":[]}`,
		"Google Photos/Trip/print-subscriptions.json": `{}`,
	})

	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}

	if result.Succeeded != 2 {
		t.Fatalf("expected 2 files extracted, got %d", result.Succeeded)
	}

	if _, err := os.Stat(filepath.Join(outputDir, "Trip", "photo1.jpg")); err != nil {
		t.Fatal("photo1.jpg not found in Trip/ subdirectory")
	}
	if _, err := os.Stat(filepath.Join(outputDir, "Trip", "video.mp4")); err != nil {
		t.Fatal("video.mp4 not found in Trip/ subdirectory")
	}
}

func TestImportTakeout_TakeoutPrefixExtractsMedia(t *testing.T) {
	// Regression: real Google Takeout zips use "Takeout/Google Photos/..." paths.
	// Previously scanOneZip only matched "Google Photos/", silently skipping all entries.
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	jpegData := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x02, 0x00, 0x00, 0xFF, 0xD9}

	createTestZip(t, takeoutDir, map[string]string{
		"Takeout/Google Photos/Trip/photo1.jpg":            string(jpegData),
		"Takeout/Google Photos/Trip/photo1.jpg.json":       `{"title":"Beach","photoTakenTime":{"timestamp":"1640000000"}}`,
		"Takeout/Google Photos/Trip/video.mp4":             "mp4data",
		"Takeout/Google Photos/Photos from 2022/other.jpg": string(jpegData),
		"Takeout/Google Photos/Trip/metadata.json":         `{"albums":[]}`,
	})

	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}

	if result.Succeeded != 3 {
		t.Fatalf("expected 3 files extracted, got %d", result.Succeeded)
	}

	// Album media goes into subdirectory
	if _, err := os.Stat(filepath.Join(outputDir, "Trip", "photo1.jpg")); err != nil {
		t.Error("photo1.jpg not found in Trip/ subdirectory")
	}
	if _, err := os.Stat(filepath.Join(outputDir, "Trip", "video.mp4")); err != nil {
		t.Error("video.mp4 not found in Trip/ subdirectory")
	}

	// Year folder media is flattened to output root
	if _, err := os.Stat(filepath.Join(outputDir, "other.jpg")); err != nil {
		t.Error("other.jpg not found in output root (year folder should be flattened)")
	}

	// Verify metadata was applied from sidecar
	destPath := filepath.Join(outputDir, "Trip", "photo1.jpg")
	data, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal("reading photo1.jpg:", err)
	}
	if !strings.Contains(string(data), "Beach") {
		t.Error("XMP metadata should contain title 'Beach' from sidecar")
	}
	info, err := os.Stat(destPath)
	if err != nil {
		t.Fatal(err)
	}
	wantTime := time.Unix(1640000000, 0)
	if !info.ModTime().Equal(wantTime) {
		t.Errorf("ModTime = %v, want %v", info.ModTime(), wantTime)
	}
}

func TestImportTakeout_SkipsNonMedia(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/readme.html": "<html>hi</html>",
		"Google Photos/data.json":   "{}",
	})

	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}

	if result.Succeeded != 0 {
		t.Fatalf("expected 0 files extracted, got %d", result.Succeeded)
	}
}

func TestImportTakeout_MultipleZips(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Album1/a.jpg": "data1",
	})
	_ = os.Rename(filepath.Join(takeoutDir, "takeout.zip"), filepath.Join(takeoutDir, "takeout-001.zip"))

	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Album2/b.png": "data2",
	})
	_ = os.Rename(filepath.Join(takeoutDir, "takeout.zip"), filepath.Join(takeoutDir, "takeout-002.zip"))

	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}

	if result.Succeeded != 2 {
		t.Fatalf("expected 2 files, got %d", result.Succeeded)
	}
}

func TestImportTakeout_SkipsAlreadyImported(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Album/photo.jpg": "jpegdata",
	})

	// Pre-populate the import log as if the file was already imported.
	logPath := filepath.Join(outputDir, ".photo-copy-import.log")
	if err := os.WriteFile(logPath, []byte("Album/photo.jpg\n"), 0644); err != nil {
		t.Fatal(err)
	}

	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}

	if result.Succeeded != 0 {
		t.Errorf("expected 0 succeeded (file should be skipped), got %d", result.Succeeded)
	}
	if result.Skipped != 1 {
		t.Errorf("expected 1 skipped, got %d", result.Skipped)
	}
}

func TestImportTakeout_DuplicateFilenameRenames(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	// Pre-create a file that will collide with the zip's Album/photo.jpg
	if err := os.MkdirAll(filepath.Join(outputDir, "Album"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outputDir, "Album", "photo.jpg"), []byte("existing"), 0644); err != nil {
		t.Fatal(err)
	}

	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Album/photo.jpg": "new data",
	})

	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}

	if result.Succeeded != 1 {
		t.Fatalf("expected 1 file extracted, got %d", result.Succeeded)
	}

	// Original file should be untouched
	data, err := os.ReadFile(filepath.Join(outputDir, "Album", "photo.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "existing" {
		t.Errorf("original file was overwritten, got %q", string(data))
	}

	// New file should be renamed to photo_1.jpg in the Album subdirectory
	data, err = os.ReadFile(filepath.Join(outputDir, "Album", "photo_1.jpg"))
	if err != nil {
		t.Fatal("Album/photo_1.jpg not found — duplicate rename did not work")
	}
	if string(data) != "new data" {
		t.Errorf("renamed file has wrong content: %q", string(data))
	}
}

func TestImportTakeout_CollisionRerunSkips(t *testing.T) {
	// When a collision renames photo.jpg to photo_1.jpg, the import log records
	// the source key (Album/photo.jpg) so reruns skip instead of creating photo_2.jpg.
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	// Pre-create a file to force a collision.
	if err := os.MkdirAll(filepath.Join(outputDir, "Album"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outputDir, "Album", "photo.jpg"), []byte("existing"), 0644); err != nil {
		t.Fatal(err)
	}

	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Album/photo.jpg": "new data",
	})

	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, true)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("expected 1 succeeded, got %d", result.Succeeded)
	}

	// Import log should contain the source key so reruns recognize it.
	logData, err := os.ReadFile(filepath.Join(outputDir, ".photo-copy-import.log"))
	if err != nil {
		t.Fatal("import log not found")
	}
	if !strings.Contains(string(logData), "Album/photo.jpg") {
		t.Errorf("import log should contain source key 'Album/photo.jpg', got: %q", string(logData))
	}

	// Second run: should skip, not create photo_2.jpg.
	result, err = ImportTakeout(context.Background(), takeoutDir, outputDir, nil, true)
	if err != nil {
		t.Fatalf("second import failed: %v", err)
	}
	if result.Skipped != 1 {
		t.Errorf("second run: expected 1 skipped, got %d", result.Skipped)
	}
	if result.Succeeded != 0 {
		t.Errorf("second run: expected 0 succeeded, got %d", result.Succeeded)
	}
	if _, err := os.Stat(filepath.Join(outputDir, "Album", "photo_2.jpg")); err == nil {
		t.Error("photo_2.jpg should NOT exist — second run should skip, not re-import")
	}
}

func TestImportTakeout_RerunSkipsAllFiles(t *testing.T) {
	// Uses a valid JPEG with a matching sidecar so metadata embedding actually
	// changes the file size, exercising the path that motivated the log-based skip.
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	// Minimal valid JPEG that jpegmeta.SetMetadata can write XMP into.
	jpegData := string([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x02, 0x00, 0x00, 0xFF, 0xD9})

	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Trip/photo.jpg":                                        jpegData,
		"Google Photos/Trip/photo.jpg.supplemental-metadata.json":             `{"title":"Beach","description":"Nice day","photoTakenTime":{"timestamp":"1640000000"}}`,
		"Google Photos/Photos from 2022/other.jpg":                            jpegData,
		"Google Photos/Photos from 2022/other.jpg.supplemental-metadata.json": `{"title":"Park","photoTakenTime":{"timestamp":"1650000000"}}`,
	})

	// First run: extract everything with metadata enabled (the default path).
	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("first import failed: %v", err)
	}
	if result.Succeeded != 2 {
		t.Fatalf("first run: expected 2 succeeded, got %d", result.Succeeded)
	}

	// Verify metadata was actually embedded (file size changed from zip entry).
	tripPhoto := filepath.Join(outputDir, "Trip", "photo.jpg")
	info, err := os.Stat(tripPhoto)
	if err != nil {
		t.Fatalf("photo.jpg not found: %v", err)
	}
	if info.Size() == int64(len(jpegData)) {
		t.Fatal("metadata embedding did not change file size — test is not exercising the right path")
	}

	// Import log should have been created.
	logPath := filepath.Join(outputDir, ".photo-copy-import.log")
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("import log not created: %v", err)
	}

	// Second run: everything should be skipped via import log.
	result, err = ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("second import failed: %v", err)
	}
	if result.Succeeded != 0 {
		t.Errorf("second run: expected 0 succeeded, got %d", result.Succeeded)
	}
	if result.Skipped != 2 {
		t.Errorf("second run: expected 2 skipped, got %d", result.Skipped)
	}

	// No duplicate files should have been created.
	entries, _ := os.ReadDir(filepath.Join(outputDir, "Trip"))
	for _, e := range entries {
		if strings.Contains(e.Name(), "_1") {
			t.Errorf("unexpected duplicate file: %s", e.Name())
		}
	}
}

func TestImportTakeout_CancelledBeforeStart(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Trip/photo1.jpg": "jpegdata",
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	_, err := ImportTakeout(ctx, takeoutDir, outputDir, nil, false)
	if err == nil {
		t.Fatal("expected error from cancelled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got: %v", err)
	}
}

func TestImportTakeout_CancelledDuringExtraction(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	const fileCount = 20
	files := make(map[string]string, fileCount)
	for i := range fileCount {
		files[fmt.Sprintf("Google Photos/Album/photo%d.jpg", i)] = strings.Repeat("x", 1024)
	}
	createTestZip(t, takeoutDir, files)

	ctx, cancel := context.WithCancel(context.Background())

	// Cancel deterministically after the first file is extracted.
	extracted := 0
	afterExtract := func() {
		extracted++
		if extracted == 1 {
			cancel()
		}
	}

	result, err := ImportTakeout(ctx, takeoutDir, outputDir, nil, false, withAfterExtract(afterExtract))
	if err == nil {
		t.Fatal("expected error from cancelled context during extraction")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got: %v", err)
	}
	// Verify partial extraction — some files should exist in Album/ but not all
	albumDir := filepath.Join(outputDir, "Album")
	entries, _ := os.ReadDir(albumDir)
	if len(entries) == 0 {
		t.Error("expected at least one extracted file before cancellation")
	}
	if result != nil && result.Succeeded >= fileCount {
		t.Error("expected partial extraction, but all files were extracted")
	}
}

func TestImportTakeout_CancelledDuringExtractFile(t *testing.T) {
	// Exercises the ctx.Err() check after extractFile fails due to cancellation.
	// Uses beforeExtract to cancel the context right before the second file's
	// extractFile call (after the top-of-loop ctx.Err() check has already passed).
	// extractFile then fails inside copyWithContext, and the post-failure
	// ctx.Err() check returns context.Canceled immediately.
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	files := make(map[string]string, 5)
	for i := range 5 {
		files[fmt.Sprintf("Google Photos/Album/photo%d.jpg", i)] = strings.Repeat("x", 1024)
	}
	createTestZip(t, takeoutDir, files)

	ctx, cancel := context.WithCancel(context.Background())

	// Cancel right before the second extractFile call, after the top-of-loop
	// ctx.Err() check has passed. This ensures extractFile runs with a
	// cancelled context and fails, hitting the post-failure ctx.Err() branch.
	extractCount := 0
	beforeExtract := func() {
		extractCount++
		if extractCount == 2 {
			cancel()
		}
	}

	result, err := ImportTakeout(ctx, takeoutDir, outputDir, nil, false, withBeforeExtract(beforeExtract))
	if err == nil {
		t.Fatal("expected error from cancelled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil result")
	}
	// Should have exactly 1 successful extraction before cancellation stopped the rest
	if result.Succeeded != 1 {
		t.Errorf("expected 1 succeeded, got %d", result.Succeeded)
	}
	// The cancelled extractFile should NOT be recorded as a per-file error
	if result.Failed > 0 {
		t.Errorf("expected 0 failed (cancellation should not record file errors), got %d", result.Failed)
	}
}

func TestImportTakeout_AlbumSubdirectory(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()
	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Trip to Paris/photo.jpg": "jpegdata",
		"Google Photos/Trip to Paris/video.mp4": "mp4data",
	})
	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 2 {
		t.Fatalf("expected 2, got %d", result.Succeeded)
	}
	if _, err := os.Stat(filepath.Join(outputDir, "Trip to Paris", "photo.jpg")); err != nil {
		t.Error("expected photo.jpg in Trip to Paris/ subdirectory")
	}
	if _, err := os.Stat(filepath.Join(outputDir, "Trip to Paris", "video.mp4")); err != nil {
		t.Error("expected video.mp4 in Trip to Paris/ subdirectory")
	}
}

func TestImportTakeout_YearFolderFlattened(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()
	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Photos from 2022/photo.jpg": "jpegdata",
	})
	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("expected 1, got %d", result.Succeeded)
	}
	if _, err := os.Stat(filepath.Join(outputDir, "photo.jpg")); err != nil {
		t.Error("expected photo.jpg in output root")
	}
	if _, err := os.Stat(filepath.Join(outputDir, "Photos from 2022")); err == nil {
		t.Error("year folder subdirectory should not be created")
	}
}

func TestImportTakeout_DedupYearVsAlbum(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()
	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Trip/photo.jpg":             "jpegdata1234",
		"Google Photos/Photos from 2022/photo.jpg": "jpegdata1234",
	})
	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("expected 1 (deduped), got %d", result.Succeeded)
	}
	if _, err := os.Stat(filepath.Join(outputDir, "Trip", "photo.jpg")); err != nil {
		t.Error("expected photo.jpg in Trip/")
	}
	if _, err := os.Stat(filepath.Join(outputDir, "photo.jpg")); err == nil {
		t.Error("year folder photo.jpg should have been deduped away")
	}
}

func TestImportTakeout_DedupDifferentSizeKeptBoth(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()
	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Trip/photo.jpg":             "short",
		"Google Photos/Photos from 2022/photo.jpg": "muchlongerdata",
	})
	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 2 {
		t.Fatalf("expected 2, got %d", result.Succeeded)
	}
}

func TestImportTakeout_NoMetadataFlag(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()
	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Trip/photo.jpg":      "jpegdata",
		"Google Photos/Trip/photo.jpg.json": `{"title":"My Photo","photoTakenTime":{"timestamp":"1640000000"}}`,
	})
	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, true)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("expected 1, got %d", result.Succeeded)
	}
	if _, err := os.Stat(filepath.Join(outputDir, "Trip", "photo.jpg")); err != nil {
		t.Error("expected photo.jpg to be extracted")
	}

	// Verify metadata was NOT applied — mtime should not match sidecar timestamp.
	info, err := os.Stat(filepath.Join(outputDir, "Trip", "photo.jpg"))
	if err != nil {
		t.Fatal("photo.jpg not found")
	}
	sidecarTime := time.Unix(1640000000, 0)
	if info.ModTime().Equal(sidecarTime) {
		t.Error("file mtime should not match sidecar timestamp when --no-metadata is set")
	}
}

func TestImportTakeout_SupplementalMetadataSidecar(t *testing.T) {
	// Regression: newer Google Takeout exports use ".supplemental-metadata.json"
	// instead of ".json" for sidecar files.
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	jpegData := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x02, 0x00, 0x00, 0xFF, 0xD9}

	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Trip/photo.jpg":                            string(jpegData),
		"Google Photos/Trip/photo.jpg.supplemental-metadata.json": `{"title":"Beach","description":"Sunny","photoTakenTime":{"timestamp":"1640000000"}}`,
	})

	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("expected 1 file, got %d", result.Succeeded)
	}

	destPath := filepath.Join(outputDir, "Trip", "photo.jpg")

	// Verify filesystem timestamp was set from sidecar.
	info, err := os.Stat(destPath)
	if err != nil {
		t.Fatal("photo.jpg not found")
	}
	wantTime := time.Unix(1640000000, 0)
	if !info.ModTime().Equal(wantTime) {
		t.Errorf("ModTime = %v, want %v", info.ModTime(), wantTime)
	}

	// Verify XMP metadata was embedded.
	data, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal("reading photo.jpg:", err)
	}
	content := string(data)
	if !strings.Contains(content, "Beach") {
		t.Error("XMP metadata should contain title 'Beach'")
	}
	if !strings.Contains(content, "Sunny") {
		t.Error("XMP metadata should contain description 'Sunny'")
	}
}

func TestImportTakeout_MetadataFromJSON(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	// Create a minimal valid JPEG with SOI marker so jpegmeta.SetMetadata works
	jpegData := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x02, 0x00, 0x00, 0xFF, 0xD9}

	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Trip/photo.jpg":      string(jpegData),
		"Google Photos/Trip/photo.jpg.json": `{"title":"Beach","description":"Nice day","photoTakenTime":{"timestamp":"1640000000"}}`,
	})

	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("expected 1 file, got %d", result.Succeeded)
	}

	destPath := filepath.Join(outputDir, "Trip", "photo.jpg")

	// Verify filesystem timestamp was set from JSON sidecar
	info, err := os.Stat(destPath)
	if err != nil {
		t.Fatal("photo.jpg not found")
	}
	wantTime := time.Unix(1640000000, 0)
	if !info.ModTime().Equal(wantTime) {
		t.Errorf("ModTime = %v, want %v", info.ModTime(), wantTime)
	}

	// Verify XMP metadata was embedded in the JPEG
	data, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal("reading photo.jpg:", err)
	}
	content := string(data)
	if !strings.Contains(content, "Beach") {
		t.Error("XMP metadata should contain title 'Beach'")
	}
	if !strings.Contains(content, "Nice day") {
		t.Error("XMP metadata should contain description 'Nice day'")
	}
}

func TestImportTakeout_MetadataFromCrossZipSidecar(t *testing.T) {
	// Media in one zip, JSON sidecar in another — metadata should still be applied.
	dir := t.TempDir()
	outputDir := t.TempDir()

	// Minimal valid JPEG for XMP embedding
	jpegData := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x02, 0x00, 0x00, 0xFF, 0xD9}

	createTestZip(t, dir, map[string]string{
		"Google Photos/Trip/photo.jpg": string(jpegData),
	})
	_ = os.Rename(filepath.Join(dir, "takeout.zip"), filepath.Join(dir, "takeout-001.zip"))
	createTestZip(t, dir, map[string]string{
		"Google Photos/Trip/photo.jpg.json": `{"title":"Cross-Zip Title","description":"Split archive","photoTakenTime":{"timestamp":"1640000000"}}`,
	})
	_ = os.Rename(filepath.Join(dir, "takeout.zip"), filepath.Join(dir, "takeout-002.zip"))

	result, err := ImportTakeout(context.Background(), dir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("expected 1 file, got %d", result.Succeeded)
	}

	destPath := filepath.Join(outputDir, "Trip", "photo.jpg")

	// Verify filesystem timestamp was set from cross-zip sidecar
	info, err := os.Stat(destPath)
	if err != nil {
		t.Fatal("photo.jpg not found")
	}
	wantTime := time.Unix(1640000000, 0)
	if !info.ModTime().Equal(wantTime) {
		t.Errorf("ModTime = %v, want %v", info.ModTime(), wantTime)
	}

	// Verify XMP metadata was embedded from the cross-zip sidecar
	data, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal("reading photo.jpg:", err)
	}
	content := string(data)
	if !strings.Contains(content, "Cross-Zip Title") {
		t.Error("XMP metadata should contain title 'Cross-Zip Title' from cross-zip sidecar")
	}
	if !strings.Contains(content, "Split archive") {
		t.Error("XMP metadata should contain description 'Split archive' from cross-zip sidecar")
	}
}

func TestImportTakeout_CrossZipSidecarWithDuplicatePaths(t *testing.T) {
	// Both zips contain the same sidecar path but with different content.
	// The scanner records which zip the sidecar was matched from; extraction
	// must read from the recorded zip, not from whichever zip happens to
	// contain the same entry name.
	dir := t.TempDir()
	outputDir := t.TempDir()

	jpegData := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x02, 0x00, 0x00, 0xFF, 0xD9}

	// Zip 1: has both the media and a sidecar with title "Zip1 Title"
	createTestZip(t, dir, map[string]string{
		"Google Photos/Trip/photo.jpg":      string(jpegData),
		"Google Photos/Trip/photo.jpg.json": `{"title":"Zip1 Title","photoTakenTime":{"timestamp":"1640000000"}}`,
	})
	_ = os.Rename(filepath.Join(dir, "takeout.zip"), filepath.Join(dir, "takeout-001.zip"))

	// Zip 2: has the same sidecar path but different content
	createTestZip(t, dir, map[string]string{
		"Google Photos/Trip/photo.jpg.json": `{"title":"Zip2 Title","photoTakenTime":{"timestamp":"1650000000"}}`,
	})
	_ = os.Rename(filepath.Join(dir, "takeout.zip"), filepath.Join(dir, "takeout-002.zip"))

	result, err := ImportTakeout(context.Background(), dir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("expected 1 file, got %d", result.Succeeded)
	}

	// The media is in zip 1, and the scanner matches the sidecar from zip 1
	// (same zip as the media, scanned first). Verify zip 1's metadata is used.
	destPath := filepath.Join(outputDir, "Trip", "photo.jpg")
	data, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal("reading photo.jpg:", err)
	}
	content := string(data)
	if !strings.Contains(content, "Zip1 Title") {
		t.Error("should use sidecar from the same zip as the media (Zip1 Title)")
	}
	if strings.Contains(content, "Zip2 Title") {
		t.Error("should NOT use sidecar from a different zip (Zip2 Title)")
	}
}

func TestImportTakeout_CrossZipSidecarMediaInLaterZip(t *testing.T) {
	// Media in zip 2, both zips have the same sidecar path.
	// The sidecar from zip 2 (same zip as media) should be used.
	dir := t.TempDir()
	outputDir := t.TempDir()

	jpegData := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x02, 0x00, 0x00, 0xFF, 0xD9}

	// Zip 1: only has a sidecar (different content than zip 2)
	createTestZip(t, dir, map[string]string{
		"Google Photos/Trip/photo.jpg.json": `{"title":"Zip1 Title","photoTakenTime":{"timestamp":"1640000000"}}`,
	})
	_ = os.Rename(filepath.Join(dir, "takeout.zip"), filepath.Join(dir, "takeout-001.zip"))

	// Zip 2: has both the media and a sidecar
	createTestZip(t, dir, map[string]string{
		"Google Photos/Trip/photo.jpg":      string(jpegData),
		"Google Photos/Trip/photo.jpg.json": `{"title":"Zip2 Title","photoTakenTime":{"timestamp":"1650000000"}}`,
	})
	_ = os.Rename(filepath.Join(dir, "takeout.zip"), filepath.Join(dir, "takeout-002.zip"))

	result, err := ImportTakeout(context.Background(), dir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("expected 1 file, got %d", result.Succeeded)
	}

	destPath := filepath.Join(outputDir, "Trip", "photo.jpg")
	data, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal("reading photo.jpg:", err)
	}
	content := string(data)
	if !strings.Contains(content, "Zip2 Title") {
		t.Error("should use sidecar from the same zip as the media (Zip2 Title)")
	}
	if strings.Contains(content, "Zip1 Title") {
		t.Error("should NOT use sidecar from a different zip (Zip1 Title)")
	}
}

func TestImportTakeout_NoSidecarNoMetadata(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	createTestZip(t, takeoutDir, map[string]string{
		"Google Photos/Trip/photo.jpg": "jpegdata",
		// No JSON sidecar
	})

	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("expected 1 file, got %d", result.Succeeded)
	}

	// File should still be extracted even without sidecar
	if _, err := os.Stat(filepath.Join(outputDir, "Trip", "photo.jpg")); err != nil {
		t.Error("photo.jpg not found")
	}
}

func TestImportTakeout_ZeroTimestampUsesZipModTime(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	// Create a zip with custom modification times using zip.CreateHeader
	zipPath := filepath.Join(takeoutDir, "takeout.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)

	customTime := time.Date(2020, 6, 15, 12, 0, 0, 0, time.UTC)

	// Add media file with custom mod time
	header := &zip.FileHeader{
		Name:     "Google Photos/Trip/photo.jpg",
		Method:   zip.Deflate,
		Modified: customTime,
	}
	fw, err := w.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte("jpegdata")); err != nil {
		t.Fatal(err)
	}

	// Add JSON sidecar with zero timestamp
	header2 := &zip.FileHeader{
		Name:     "Google Photos/Trip/photo.jpg.json",
		Method:   zip.Deflate,
		Modified: customTime,
	}
	fw2, err := w.CreateHeader(header2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw2.Write([]byte(`{"title":"Photo","photoTakenTime":{"timestamp":"0"}}`)); err != nil {
		t.Fatal(err)
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, nil, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("expected 1 file, got %d", result.Succeeded)
	}

	// With zero timestamp in sidecar, should fall back to zip entry mod time
	info, err := os.Stat(filepath.Join(outputDir, "Trip", "photo.jpg"))
	if err != nil {
		t.Fatal("photo.jpg not found")
	}
	// The file's mod time should be set to the zip entry's modification time
	if !info.ModTime().Equal(customTime) {
		t.Errorf("ModTime = %v, want %v (zip entry mod time)", info.ModTime(), customTime)
	}
}

func TestImportTakeout_NoSidecarLogsZIPDate(t *testing.T) {
	takeoutDir := t.TempDir()
	outputDir := t.TempDir()

	// Build a zip whose media entry has a non-zero modification time but no
	// JSON sidecar, so applyTakeoutMetadata takes the "skip, no sidecar" path.
	zipPath := filepath.Join(takeoutDir, "takeout.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	customTime := time.Date(2020, 6, 15, 12, 0, 0, 0, time.UTC)
	header := &zip.FileHeader{
		Name:     "Google Photos/Trip/photo.jpg",
		Method:   zip.Deflate,
		Modified: customTime,
	}
	fw, err := w.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte("jpegdata")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	log := logging.New(false, &buf)

	result, err := ImportTakeout(context.Background(), takeoutDir, outputDir, log, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("expected 1 file, got %d", result.Succeeded)
	}

	if want := "extracted Trip/photo.jpg (" + customTime.Format("2006-01-02") + ")"; !strings.Contains(buf.String(), want) {
		t.Fatalf("expected log line %q, got:\n%s", want, buf.String())
	}
	bareDir := t.TempDir()
	if _, err := ImportTakeout(context.Background(), takeoutDir, bareDir, log, true); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(bareDir, "Trip", "photo.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if info.ModTime().Equal(customTime) {
		t.Fatal("bare extraction used the ZIP date with --no-metadata")
	}
}

func TestDownloadRejectsUnsafeArchivePaths(t *testing.T) {
	for _, name := range []string{
		"Google Photos/../escape.jpg",
		"Takeout/Google Photos/Album/../../escape.jpg",
		"Google Photos/Album/..\\escape.jpg",
		"Google Photos/Album/C:escape.jpg",
		"Google Photos//escape.jpg",
		"Google Photos/Album/./escape.jpg",
	} {
		t.Run(name, func(t *testing.T) {
			takeoutDir := t.TempDir()
			parent := t.TempDir()
			output := filepath.Join(parent, "output")
			createTestZip(t, takeoutDir, map[string]string{name: "untrusted media"})
			result, err := Download(context.Background(), takeoutDir, output, nil, true)
			if err == nil || !strings.Contains(err.Error(), "unsafe Takeout archive entry") {
				t.Fatalf("got %v, want unsafe archive error", err)
			}
			if result.Succeeded != 0 {
				t.Fatalf("extracted %d unsafe files", result.Succeeded)
			}
			entries, err := os.ReadDir(parent)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || entries[0].Name() != "output" {
				t.Fatalf("wrote outside output: %v", entries)
			}
		})
	}
}

func TestDownloadRejectsArchiveSymlink(t *testing.T) {
	takeoutDir := t.TempDir()
	archive, err := os.Create(filepath.Join(takeoutDir, "takeout.zip"))
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(archive)
	header := &zip.FileHeader{Name: "Google Photos/Album/link.jpg"}
	header.SetMode(os.ModeSymlink | 0777)
	entry, err := writer.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("/outside.jpg")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Download(context.Background(), takeoutDir, t.TempDir(), nil, true); err == nil {
		t.Fatal("accepted archive symlink")
	}
}

func TestDownloadCannotFollowOutputSymlinks(t *testing.T) {
	for _, target := range []string{"Album", importLogFile, "Album/photo.jpg"} {
		t.Run(target, func(t *testing.T) {
			takeoutDir, output, outside := t.TempDir(), t.TempDir(), t.TempDir()
			if err := os.MkdirAll(filepath.Join(output, "Album"), 0755); err != nil {
				t.Fatal(err)
			}
			destination := outside
			if target != "Album" {
				destination = filepath.Join(outside, "target")
				if err := os.WriteFile(destination, []byte("original\n"), 0644); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Remove(filepath.Join(output, "Album")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(destination, filepath.Join(output, target)); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			createTestZip(t, takeoutDir, map[string]string{"Google Photos/Album/photo.jpg": "media"})
			result, err := Download(context.Background(), takeoutDir, output, nil, false)
			if err == nil && result.Failed == 0 {
				t.Fatal("accepted escaping output symlink")
			}
			entries, err := os.ReadDir(outside)
			if err != nil {
				t.Fatal(err)
			}
			if target == "Album" {
				if len(entries) != 0 {
					t.Fatalf("wrote into symlink target: %v", entries)
				}
			} else {
				data, err := os.ReadFile(destination)
				if err != nil || string(data) != "original\n" {
					t.Fatalf("changed symlink target: %q, %v", data, err)
				}
			}
		})
	}
}

func TestImportTakeoutMetadataStaysInOpenedRoot(t *testing.T) {
	takeout, parent, outside := t.TempDir(), t.TempDir(), t.TempDir()
	output := filepath.Join(parent, "output")
	moved := filepath.Join(parent, "moved")
	if err := os.MkdirAll(filepath.Join(outside, "Album"), 0755); err != nil {
		t.Fatal(err)
	}
	original := []byte{0xff, 0xd8, 0xff, 0xe0, 0, 2, 0xff, 0xd9}
	outsidePath := filepath.Join(outside, "Album", "photo.jpg")
	if err := os.WriteFile(outsidePath, original, 0644); err != nil {
		t.Fatal(err)
	}
	createTestZip(t, takeout, map[string]string{
		"Google Photos/Album/photo.jpg":      string(original),
		"Google Photos/Album/photo.jpg.json": `{"title":"Embedded title","photoTakenTime":{"timestamp":"1640000000"}}`,
	})
	before := func() {
		if err := os.Rename(output, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, output); err != nil {
			t.Fatal(err)
		}
	}
	result, err := ImportTakeout(context.Background(), takeout, output, nil, false, withBeforeExtract(before))
	if err != nil || result.Succeeded != 1 {
		t.Fatalf("import: %v, %v", result, err)
	}
	data, err := os.ReadFile(outsidePath)
	if err != nil || !bytes.Equal(data, original) {
		t.Fatalf("modified outside file: %x, %v", data, err)
	}
	info, err := os.Stat(outsidePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.ModTime().Unix() == 1640000000 {
		t.Fatal("changed outside timestamp")
	}
	data, err = os.ReadFile(filepath.Join(moved, "Album", "photo.jpg"))
	if err != nil || !bytes.Contains(data, []byte("Embedded title")) {
		t.Fatalf("metadata missing from pinned output: %x, %v", data, err)
	}
	info, err = os.Stat(filepath.Join(moved, "Album", "photo.jpg"))
	if err != nil || info.ModTime().Unix() != 1640000000 {
		t.Fatalf("pinned timestamp: %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(outside, importLogFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("outside log created: %v", err)
	}
}

func TestImportTakeoutDoesNotOverwriteRacingDestination(t *testing.T) {
	takeout, output := t.TempDir(), t.TempDir()
	createTestZip(t, takeout, map[string]string{"Google Photos/Album/photo.jpg": "media"})
	path := filepath.Join(output, "Album", "photo.jpg")
	before := func() {
		if err := os.WriteFile(path, []byte("sentinel"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	result, err := ImportTakeout(context.Background(), takeout, output, nil, true, withBeforeExtract(before))
	if err != nil || result.Failed != 1 || result.Succeeded != 0 {
		t.Fatalf("result = %v, %v", result, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "sentinel" {
		t.Fatalf("overwrote existing file: %q, %v", data, err)
	}
}

func TestImportTakeoutLifecycleLogs(t *testing.T) {
	for _, scenario := range []string{"success", "empty", "resumed", "failure", "cancelled", "deadline", "partial", "zip-unavailable", "checkpoint", "metadata"} {
		t.Run(scenario, func(t *testing.T) {
			takeout, output := t.TempDir(), t.TempDir()
			files := map[string]string{"Google Photos/Photos from 2024/photo.jpg": "synthetic image"}
			if scenario == "empty" {
				files = map[string]string{"readme.txt": "no media"}
			}
			createTestZip(t, takeout, files)
			if scenario == "zip-unavailable" {
				if err := os.Rename(filepath.Join(takeout, "takeout.zip"), filepath.Join(takeout, "a.zip")); err != nil {
					t.Fatal(err)
				}
				createTestZip(t, takeout, map[string]string{"Google Photos/Photos from 2024/second.jpg": "other image"})
			}
			if scenario == "metadata" {
				files["Google Photos/Photos from 2024/photo.jpg.json"] = "invalid JSON"
				createTestZip(t, takeout, files)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var opts []importOption
			want := "completed successfully"
			switch scenario {
			case "resumed":
				if _, err := ImportTakeout(ctx, takeout, output, logging.New(false, io.Discard), true); err != nil {
					t.Fatal(err)
				}
			case "failure":
				takeout = filepath.Join(takeout, "missing")
				want = "failed"
			case "cancelled":
				opts = append(opts, withBeforeExtract(cancel))
				want = "cancelled"
			case "deadline":
				deadlineCtx, stop := context.WithDeadline(ctx, time.Unix(1, 0))
				defer stop()
				ctx = deadlineCtx
				want = "cancelled"
			case "zip-unavailable":
				opts = append(opts, withAfterExtract(func() {
					if err := os.Remove(filepath.Join(takeout, "takeout.zip")); err != nil {
						t.Fatal(err)
					}
				}))
				want = "completed with errors"
			case "checkpoint":
				opts = append(opts, withBeforeExtract(func() {
					if err := os.Mkdir(filepath.Join(output, importLogFile), 0700); err != nil {
						t.Fatal(err)
					}
				}))
				want = "completed with warnings"
			case "metadata":
				want = "completed with warnings"
			case "partial":
				opts = append(opts, withBeforeExtract(func() {
					if err := os.WriteFile(filepath.Join(output, "photo.jpg"), []byte("existing"), 0600); err != nil {
						t.Fatal(err)
					}
				}))
				want = "completed with errors"
			}
			var logs bytes.Buffer
			var progress [][2]int
			opts = append(opts, WithImportProgress(func(done, total int) {
				progress = append(progress, [2]int{done, total})
			}))
			result, err := ImportTakeout(ctx, takeout, output, logging.New(false, &logs), scenario != "metadata", opts...)
			if (err != nil) != (scenario == "failure" || scenario == "cancelled" || scenario == "deadline") {
				t.Fatalf("unexpected error: %v", err)
			}
			if err == nil {
				if len(progress) != result.Expected+1 {
					t.Fatalf("progress missing: %v", progress)
				}
				for i, pair := range progress {
					if pair != [2]int{i, result.Expected} {
						t.Fatalf("unexpected progress: %v", progress)
					}
				}
			}
			lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
			if lines[0] != "[google-takeout] Import started" {
				t.Fatalf("missing start: %s", logs.String())
			}
			last := lines[len(lines)-1]
			if !strings.HasPrefix(last, "[google-takeout] Import "+want+":") ||
				!strings.Contains(last, fmt.Sprintf("extracted=%d, skipped=%d, failed=%d, expected=%d", result.Succeeded, result.Skipped, result.Failed, result.Expected)) {
				t.Fatalf("incorrect terminal summary: %s", logs.String())
			}
			if result.EndTime.IsZero() {
				t.Fatal("result was not finished")
			}
		})
	}
}

func TestImportTakeoutUnavailableSidecarWarning(t *testing.T) {
	takeout, output := t.TempDir(), t.TempDir()
	path := createTestZip(t, takeout, map[string]string{
		"Google Photos/Photos from 2024/photo.jpg":      "image",
		"Google Photos/Photos from 2024/photo.jpg.json": `{"title":"Synthetic"}`,
	})
	archive, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	var offset int64
	for _, entry := range archive.File {
		if strings.HasSuffix(entry.Name, ".json") {
			offset, err = entry.DataOffset()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[offset] ^= 0xff
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	result, err := ImportTakeout(context.Background(), takeout, output, logging.New(false, &logs), false)
	if err != nil || result.Succeeded != 1 || len(result.Warnings) != 1 || result.Warnings[0].Message != "Metadata sidecar unavailable" {
		t.Fatalf("missing sidecar warning: %+v, %v", result, err)
	}
	if !strings.Contains(logs.String(), "Import completed with warnings:") {
		t.Fatal(logs.String())
	}
}

func TestApplyTakeoutMetadataRecordsWriteWarnings(t *testing.T) {
	for _, name := range []string{"photo.jpg", "video.mp4", "missing.png"} {
		t.Run(name, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			result := transfer.NewResult("test", "import", "")
			entry := &mediaEntry{basename: name}
			applyTakeoutMetadata(logging.New(false, io.Discard), entry, root, name, []byte(`{"title":"Synthetic","photoTakenTime":{"timestamp":"1640000000"}}`), result, false)
			want := 1
			if name == "photo.jpg" {
				want = 2
			}
			if name == "video.mp4" {
				want = 3
			}
			if len(result.Warnings) != want {
				t.Fatalf("got %d warnings, want %d", len(result.Warnings), want)
			}
		})
	}
}

func TestImportTakeoutKeepsDifferentBytesOfSameSize(t *testing.T) {
	dir := t.TempDir()
	createTestZip(t, dir, map[string]string{
		"Google Photos/Trip/photo.png":             "first",
		"Google Photos/Photos from 2022/photo.png": "other",
	})
	result, err := ImportTakeout(t.Context(), dir, t.TempDir(), nil, false)
	if err != nil || result.Succeeded != 2 {
		t.Fatalf("lost same-size media: %+v %v", result, err)
	}
}

func TestImportTakeoutCorrectsDisguisedJPEGs(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	files := map[string]string{}
	expected := map[string]string{"one.heic": "\x00\x00\x00\x18ftypheic", "two.webp": "RIFF1234WEBP", "three.png": "\x89PNG\r\n\x1a\n"}
	for name, data := range expected {
		path := "Google Photos/Trip/" + strings.TrimSuffix(name, filepath.Ext(name)) + ".JPG"
		files[path] = data
		files[path+".json"] = `{"title":"test","photoTakenTime":{"timestamp":"1714715623"}}`
	}
	createTestZip(t, src, files)
	if err := os.Mkdir(filepath.Join(dst, "Trip"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "Trip", "one.heic"), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := ImportTakeout(t.Context(), src, dst, nil, false)
	if err != nil || result.Succeeded != 3 || len(result.Warnings) != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	expected["one_1.heic"] = expected["one.heic"]
	expected["one.heic"] = "existing"
	for name, data := range expected {
		path := filepath.Join(dst, "Trip", name)
		got, err := os.ReadFile(path)
		if err != nil || string(got) != data {
			t.Fatalf("%s got %q %v", name, got, err)
		}
		if data != "existing" {
			info, err := os.Stat(path)
			if err != nil || info.ModTime().Unix() != 1714715623 {
				t.Fatalf("lost sidecar date for %s: %v", name, err)
			}
		}
	}
	result, err = ImportTakeout(t.Context(), src, dst, nil, false)
	if err != nil || result.Skipped != 3 {
		t.Fatalf("resume %+v %v", result, err)
	}
}
