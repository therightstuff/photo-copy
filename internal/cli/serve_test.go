package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeRequiresCompleteCloudDestination(t *testing.T) {
	t.Setenv("PHOTO_COPY_CONFIG_DIR", t.TempDir())
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"serve", "--workspace", t.TempDir(), "--bucket", "synthetic"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--bucket, --table and --region flags") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestServeObservesCanceledCommandContext(t *testing.T) {
	t.Setenv("PHOTO_COPY_CONFIG_DIR", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := NewRootCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"serve", "--workspace", filepath.Join(t.TempDir(), "library"), "--port", "0"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "http://127.0.0.1:") {
		t.Fatal("missing loopback launch URL")
	}
}
