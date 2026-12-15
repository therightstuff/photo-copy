package config

import (
	"reflect"
	"testing"
)

func TestSaveAndLoadLibraryConfig(t *testing.T) {
	dir := t.TempDir()
	cfg := &LibraryConfig{Workspace: t.TempDir(), Library: "synthetic", Prefix: "media", Bucket: "synthetic-bucket", Region: "us-east-1", Table: "synthetic-table", Port: 0}
	if err := SaveLibraryConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadLibraryConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, cfg) {
		t.Fatalf("loaded settings differ: %+v", loaded)
	}
	cfg.Port = 8789
	cfg.Workspace = t.TempDir()
	if err = SaveLibraryConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err = LoadLibraryConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, cfg) {
		t.Fatalf("reconfigured settings differ: %+v", loaded)
	}
}
