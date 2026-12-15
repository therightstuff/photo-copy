package s3

import (
	"context"
	"github.com/briandeitte/photo-copy/internal/config"
	"github.com/briandeitte/photo-copy/internal/logging"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRcloneBinaryName(t *testing.T) {
	tests := []struct {
		goos, goarch string
		want         string
	}{
		{"linux", "amd64", "rclone-linux-amd64"},
		{"linux", "arm64", "rclone-linux-arm64"},
		{"darwin", "amd64", "rclone-darwin-amd64"},
		{"darwin", "arm64", "rclone-darwin-arm64"},
		{"windows", "amd64", "rclone-windows-amd64.exe"},
		{"windows", "arm64", "rclone-windows-arm64.exe"},
	}

	for _, tt := range tests {
		t.Run(tt.goos+"-"+tt.goarch, func(t *testing.T) {
			got := rcloneBinaryName(tt.goos, tt.goarch)
			if got != tt.want {
				t.Errorf("rcloneBinaryName(%q, %q) = %q, want %q", tt.goos, tt.goarch, got, tt.want)
			}
		})
	}
}

func TestFindRcloneBinary(t *testing.T) {
	tmpDir := t.TempDir()
	binDir := filepath.Join(tmpDir, "tools-bin", "rclone")
	_ = os.MkdirAll(binDir, 0755)

	name := rcloneBinaryName(runtime.GOOS, runtime.GOARCH)
	fakeBin := filepath.Join(binDir, name)
	_ = os.WriteFile(fakeBin, []byte("fake"), 0755)

	got, err := findRcloneBinary(binDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != fakeBin {
		t.Errorf("got %q, want %q", got, fakeBin)
	}
}

func TestFindRcloneBinary_Missing(t *testing.T) {
	tmpDir := t.TempDir()
	_, err := findRcloneBinary(tmpDir)
	if err == nil {
		t.Fatal("expected error for missing binary")
	}
}

func TestWriteRcloneConfig(t *testing.T) {
	tmpFile, err := writeRcloneConfig("AKID", "SECRET", "us-west-2")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = os.Remove(tmpFile) }()

	data, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatalf("reading config: %v", err)
	}

	content := string(data)
	if !strings.Contains(content, "type = s3") {
		t.Fatal("missing type = s3")
	}
	if !strings.Contains(content, "access_key_id = AKID") {
		t.Fatal("missing access_key_id")
	}
	if !strings.Contains(content, "region = us-west-2") {
		t.Fatal("missing region")
	}
}

func TestWriteRcloneConfig_ContainsAllFields(t *testing.T) {
	path, err := writeRcloneConfig("AKID", "SECRET", "eu-west-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = os.Remove(path) }()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading config: %v", err)
	}

	content := string(data)
	checks := map[string]string{
		"[s3]":                       "section header",
		"type = s3":                  "type",
		"provider = AWS":             "provider",
		"access_key_id = AKID":       "access key",
		"secret_access_key = SECRET": "secret key",
		"region = eu-west-1":         "region",
	}

	for want, desc := range checks {
		if !strings.Contains(content, want) {
			t.Errorf("missing %s: %q", desc, want)
		}
	}
}

func TestWriteRcloneConfig_CreatesReadableFile(t *testing.T) {
	path, err := writeRcloneConfig("A", "B", "us-east-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = os.Remove(path) }()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}
	if info.Size() == 0 {
		t.Error("config file is empty")
	}
}

func TestRcloneBinaryName_Windows(t *testing.T) {
	name := rcloneBinaryName("windows", "amd64")
	if !strings.HasSuffix(name, ".exe") {
		t.Errorf("windows binary should end in .exe, got %q", name)
	}
}

func TestRcloneBinaryName_NonWindows(t *testing.T) {
	name := rcloneBinaryName("linux", "arm64")
	if strings.HasSuffix(name, ".exe") {
		t.Errorf("linux binary should not end in .exe, got %q", name)
	}
}

func TestRclonePathIgnoresWorkingDirectory(t *testing.T) {
	t.Setenv("PHOTO_COPY_RCLONE_PATH", "")
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	binDir := filepath.Join(dir, "tools-bin", "rclone")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, rcloneBinaryName(runtime.GOOS, runtime.GOARCH)), []byte("#!/bin/sh\nexit 99\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	client := NewClient(&config.S3Config{}, logging.New(false, nil))
	if _, err := client.Upload(context.Background(), dir, "bucket", "", true, 0, nil, "STANDARD"); err == nil {
		t.Fatal("selected untrusted working-directory executable")
	}
}

func TestRclonePathOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "verified-rclone")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PHOTO_COPY_RCLONE_PATH", path)
	got, err := rclonePath()
	if err != nil || got != path {
		t.Fatalf("got %q, %v; want %q", got, err, path)
	}
}

func TestRclonePathRejectsInvalidOverride(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(file, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	paths := []string{dir, filepath.Join(dir, "missing")}
	if runtime.GOOS != "windows" {
		paths = append(paths, file)
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			t.Setenv("PHOTO_COPY_RCLONE_PATH", path)
			if _, err := rclonePath(); err == nil {
				t.Fatal("accepted invalid override")
			}
		})
	}
}

func TestRclonePathPATH(t *testing.T) {
	dir := t.TempDir()
	name := "rclone"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	want := filepath.Join(dir, name)
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("PHOTO_COPY_RCLONE_PATH", "")
	got, err := rclonePath()
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestRclonePathRejectsRelativeOverride(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("relative-tool", []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PHOTO_COPY_RCLONE_PATH", "relative-tool")
	if _, err := rclonePath(); err == nil {
		t.Fatal("accepted relative executable")
	}
}
