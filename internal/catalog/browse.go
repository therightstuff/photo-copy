package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"sync"
)

// A native dialog runs on the app host, so its result is usable by the importer.
func nativeFolder(ctx context.Context) (string, error) {
	var name string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		name = "/usr/bin/osascript"
		args = []string{"-e", `try
return POSIX path of (choose folder with prompt "Choose a photo-copy folder")
on error number -128
return ""
end try`}
	case "windows":
		name = "powershell.exe"
		args = []string{"-NoProfile", "-STA", "-Command", `[Console]::OutputEncoding = [System.Text.Encoding]::UTF8; Add-Type -AssemblyName System.Windows.Forms; $dialog = New-Object System.Windows.Forms.FolderBrowserDialog; $dialog.Description = 'Choose a photo-copy folder'; try { if ($dialog.ShowDialog() -eq [System.Windows.Forms.DialogResult]::OK) { [Console]::Write($dialog.SelectedPath) } } finally { $dialog.Dispose() }`}
	case "linux":
		name = "zenity"
		args = []string{"--file-selection", "--directory", "--title=Choose a photo-copy folder"}
	default:
		return "", fmt.Errorf("native folder selection is unavailable on this host")
	}
	output, err := exec.CommandContext(ctx, name, args...).Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		if runtime.GOOS == "linux" && errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "", nil
		}
		return "", fmt.Errorf("cannot open the native folder picker on the app host; ensure a desktop session is available (Linux requires zenity): %w", err)
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(output), "\n"), "\r"), nil
}

func folderPickerHandler(pick func(context.Context) (string, error)) http.HandlerFunc {
	var active sync.Mutex
	return func(w http.ResponseWriter, r *http.Request) {
		if !active.TryLock() {
			http.Error(w, "A folder picker is already open on this host", http.StatusConflict)
			return
		}
		defer active.Unlock()
		path, err := pick(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, map[string]any{"path": path, "cancelled": path == ""})
	}
}
