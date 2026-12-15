package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type startupOutput struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (o *startupOutput) Write(p []byte) (int, error) {
	n, err := o.Buffer.Write(p)
	if strings.Contains(o.String(), "Open this private launch URL") {
		o.cancel()
	}
	return n, err
}

func TestWebStartupWithoutTerminalDefersWorkspace(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PHOTO_COPY_CONFIG_DIR", dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &startupOutput{cancel: cancel}
	cmd := NewRootCmd()
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetArgs([]string{"serve", "--web", "--port", "0"})
	if err := cmd.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "/setup.html#") || !strings.Contains(out.String(), "put nothing in it yourself") {
		t.Fatal(out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "library.json")); !os.IsNotExist(err) {
		t.Fatal("web launch saved settings before choosing workspace", err)
	}
}

func TestWebStartupRejectsConflictingRoutes(t *testing.T) {
	for _, flag := range []string{"--configure", "--create-bucket", "--yes"} {
		t.Run(flag, func(t *testing.T) {
			t.Setenv("PHOTO_COPY_CONFIG_DIR", t.TempDir())
			cmd := NewRootCmd()
			cmd.SetArgs([]string{"serve", "--web", flag})
			if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
				t.Fatal(err)
			}
		})
	}
}
