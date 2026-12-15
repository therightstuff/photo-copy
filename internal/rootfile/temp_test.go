package rootfile

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCreateTemp(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	first, name, err := CreateTemp(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.WriteString("private metadata"); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, other, err := CreateTemp(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if name == other {
		t.Fatal("temporary files collide")
	}
	info, err := root.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatalf("temporary file is not private: %v", info.Mode())
	}
	data, err := root.ReadFile(name)
	if err != nil || string(data) != "private metadata" {
		t.Fatalf("data = %q, %v", data, err)
	}
}

func TestCreateTempRejectsEscapingDirectory(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := os.Symlink(outside, filepath.Join(dir, "album")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if file, _, err := CreateTemp(root, "album"); err == nil {
		_ = file.Close()
		t.Fatal("created file outside root")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("outside files = %v, %v", entries, err)
	}
}
