package s3

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func rcloneBinaryName(goos, goarch string) string {
	name := fmt.Sprintf("rclone-%s-%s", goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

func findRcloneBinary(binDir string) (string, error) {
	name := rcloneBinaryName(runtime.GOOS, runtime.GOARCH)
	path := filepath.Join(binDir, name)

	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("rclone binary not found at %s: %w", path, err)
	}

	return path, nil
}

func rclonePath() (string, error) {
	if path := os.Getenv("PHOTO_COPY_RCLONE_PATH"); path != "" {
		info, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("rclone override: %w", err)
		}
		if !filepath.IsAbs(path) || info.IsDir() || (runtime.GOOS != "windows" && info.Mode()&0111 == 0) {
			return "", fmt.Errorf("PHOTO_COPY_RCLONE_PATH must be an absolute executable file path")
		}
		return path, nil
	}
	path, err := exec.LookPath("rclone")
	if err != nil {
		return "", fmt.Errorf("rclone not found: install a trusted rclone on PATH or set PHOTO_COPY_RCLONE_PATH to a verified executable: %w", err)
	}
	return path, nil
}

func writeRcloneConfig(accessKeyID, secretAccessKey, region string) (string, error) {
	if strings.ContainsAny(accessKeyID+secretAccessKey+region, "\n\r") {
		return "", fmt.Errorf("credentials must not contain newline characters")
	}

	content := fmt.Sprintf("[s3]\ntype = s3\nprovider = AWS\naccess_key_id = %s\nsecret_access_key = %s\nregion = %s\n",
		accessKeyID, secretAccessKey, region)

	f, err := os.CreateTemp("", "rclone-config-*.conf")
	if err != nil {
		return "", fmt.Errorf("creating temp config: %w", err)
	}

	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("writing config: %w", err)
	}

	_ = f.Close()
	return f.Name(), nil
}
