package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

func hostTool(name string) (string, error) {
	if path, err := exec.LookPath(name); err == nil && filepath.IsAbs(path) {
		return path, nil
	}
	// Finder launches can omit Homebrew from PATH.
	var dirs []string
	switch runtime.GOOS {
	case "darwin":
		dirs = []string{"/opt/homebrew/bin", "/usr/local/bin"}
	case "windows":
		if root := os.Getenv("LOCALAPPDATA"); filepath.IsAbs(root) {
			dirs = []string{filepath.Join(root, "Microsoft", "WinGet", "Links")}
		}
	}
	for _, dir := range dirs {
		if path, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return path, nil
		}
	}
	return "", exec.ErrNotFound
}

type posterInstaller struct {
	Name    string `json:"name"`
	program string
	args    []string
}

func availableInstaller(platform string, lookup func(string) (string, error)) posterInstaller {
	var options []posterInstaller
	switch platform {
	case "darwin":
		options = []posterInstaller{{"Homebrew", "brew", []string{"install", "ffmpeg"}}}
	case "windows":
		options = []posterInstaller{{"WinGet", "winget", []string{"install", "--exact", "--id", "Gyan.FFmpeg", "--source", "winget", "--disable-interactivity"}}}
	case "linux":
		pkexec, err := lookup("pkexec")
		if err != nil {
			return posterInstaller{}
		}
		for _, name := range []string{"apt-get", "dnf"} {
			if path, err := lookup(name); err == nil {
				return posterInstaller{name, pkexec, []string{path, "install", "-y", "ffmpeg"}}
			}
		}
	}
	for _, option := range options {
		if path, err := lookup(option.program); err == nil {
			option.program = path
			return option
		}
	}
	return posterInstaller{}
}

func (p posterInstaller) install(ctx context.Context) error {
	if p.program == "" {
		return errors.New("no supported FFmpeg installer found")
	}
	cmd := exec.CommandContext(ctx, p.program, p.args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s failed. Check the Photo Copy terminal: %w", p.Name, err)
	}
	tool, err := hostTool("ffmpeg")
	if err != nil {
		return errors.New("installation finished but FFmpeg was not found. Restart Photo Copy from a new terminal and check PATH")
	}
	check, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err = exec.CommandContext(check, tool, "-version").Run(); err != nil {
		return fmt.Errorf("FFmpeg verification failed: %w", err)
	}
	return nil
}

func (a *App) previewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/previews/sample", a.previewSample)
	mux.HandleFunc("GET /api/previews/settings", a.previewSettingsHTTP)
	mux.HandleFunc("POST /api/previews/settings", a.previewSettingsHTTP)
	mux.HandleFunc("POST /api/previews/downsample", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			IDs []string `json:"ids"`
			selectionRef
		}
		if !decode(w, r, &body) || !a.resolveSelection(w, &body.IDs, body.selectionRef, true) {
			return
		}
		if !body.Confirmed {
			http.Error(w, "Confirm thumbnail replacement and possible cloud charges", http.StatusBadRequest)
			return
		}
		accepted(w, a.downsamplePreviews(body.IDs))
	})
	mux.HandleFunc("POST /api/previews/backfill", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Confirm bool `json:"confirm"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !body.Confirm {
			http.Error(w, "Confirm preview backfill and possible cloud charges", http.StatusBadRequest)
			return
		}
		accepted(w, a.BackfillPreviews())
	})
	mux.HandleFunc("POST /api/previews/install", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Installer string `json:"installer"`
		}
		if !decode(w, r, &body) {
			return
		}
		opts, cloud := a.storageSnapshot()
		installer := availableInstaller(runtime.GOOS, hostTool)
		if _, err := hostTool("ffmpeg"); err == nil || cloud == nil || opts.CatalogVersion != 2 || installer.Name == "" || body.Installer != installer.Name {
			http.Error(w, "FFmpeg installation unavailable. Reload to check host tools.", http.StatusConflict)
			return
		}
		accepted(w, a.start("Install FFmpeg", installer.install))
	})
}

func posterStatus(opts Options, cloud Cloud) *posterInstaller {
	if cloud == nil || opts.CatalogVersion != 2 {
		return nil
	}
	if _, err := hostTool("ffmpeg"); err == nil {
		return nil
	}
	p := availableInstaller(runtime.GOOS, hostTool)
	return &p
}
