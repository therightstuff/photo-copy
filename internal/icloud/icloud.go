package icloud

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/briandeitte/photo-copy/internal/config"
	"github.com/briandeitte/photo-copy/internal/logging"
)

type Client struct {
	cfg *config.ICloudConfig
	log *logging.Logger
}

func NewClient(cfg *config.ICloudConfig, log *logging.Logger) *Client {
	return &Client{cfg: cfg, log: log}
}

// FindTool locates an explicitly selected executable or a tool installed on PATH.
// It never searches the checkout or current working directory.
func FindTool(name, envVar string) (string, error) {
	if path := os.Getenv(envVar); path != "" {
		info, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("%s path from %s not found: %w", name, envVar, err)
		}
		if !filepath.IsAbs(path) || info.IsDir() || (runtime.GOOS != "windows" && info.Mode()&0111 == 0) {
			return "", fmt.Errorf("%s must be an absolute executable file path", envVar)
		}
		return path, nil
	}
	if path, err := exec.LookPath(name); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("%s not found: install a trusted copy on PATH or set %s to a verified executable", name, envVar)
}

func toolBinaryName(name, goos, goarch string) string {
	binName := fmt.Sprintf("%s-%s-%s", name, goos, goarch)
	if goos == "windows" {
		binName += ".exe"
	}
	return binName
}
