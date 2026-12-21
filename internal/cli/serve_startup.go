package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/briandeitte/photo-copy/internal/catalog"
	"github.com/briandeitte/photo-copy/internal/config"
	"github.com/spf13/cobra"
)

func chooseStartupMode(cmd *cobra.Command, configure, web bool) (mode string, err error) {
	if web && (configure || cmd.Flags().Changed("create-bucket") || cmd.Flags().Changed("yes")) {
		return "", fmt.Errorf("--web cannot be combined with --configure, --create-bucket or --yes; create buckets through web Storage setup")
	}
	if web {
		return "web", nil
	}
	if configure {
		return "terminal", nil
	}
	// Explicit configuration flags select the CLI route; --port alone still permits the opening choice.
	for _, name := range []string{"catalog-version", "workspace", "bucket", "region", "table", "library", "prefix", "create-bucket", "yes"} {
		if cmd.Flags().Changed(name) {
			return "terminal", nil
		}
	}
	saved, loadErr := config.LoadLibraryConfig(config.DefaultDir())
	if loadErr != nil && !errors.Is(loadErr, config.ErrNotConfigured) {
		return "", fmt.Errorf("loading startup preference (use --configure to replace malformed settings): %w", loadErr)
	}
	if loadErr == nil && (saved.SetupMode == "web" || saved.SetupMode == "terminal") {
		return saved.SetupMode, nil
	}
	session, err := newSetupTerminal(cmd)
	if err != nil {
		return "", fmt.Errorf("choose setup interactively, or run 'photo-copy serve --web' to configure in the browser, 'photo-copy serve --configure' for prompts, or supply --workspace PATH and cloud flags: %w", err)
	}
	defer func() { err = errors.Join(err, session.close()) }()
	current := "web"
	for {
		answer, e := session.ask("Setup interface (web / terminal)", "Configure your photo library in the web interface, or use terminal prompts / CLI flags.\n"+catalog.WorkspaceExplanation+"\nWeb setup lets you choose the workspace before configuring sources and storage. Choices are remembered; no import or AWS creation happens automatically.", current)
		if e != nil {
			return "", e
		}
		switch strings.ToLower(answer) {
		case "web", "w", "1":
			return "web", nil
		case "terminal", "cli", "t", "2":
			return "terminal", nil
		default:
			_, _ = fmt.Fprintln(session.terminal, "Choose web or terminal.")
		}
	}
}

// serveLibrary starts the private listener before opening a workspace when using web setup.
func serveLibrary(cmd *cobra.Command, cfg config.LibraryConfig, webSetup bool) (result error) {
	restartRequested := false
	restartPort := ""
	defer func() {
		if restartRequested && result == nil && cmd.Context().Err() == nil {
			result = relaunchLibrary(restartPort)
		}
	}()
	if cfg.Port < 0 || cfg.Port > 65535 {
		return fmt.Errorf("port must be between 0 and 65535; pass --port to correct it")
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.Port))
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	host := listener.Addr().String()
	_, restartPort, err = net.SplitHostPort(host)
	if err != nil {
		return err
	}
	restart := make(chan struct{}, 1)
	var restarting, disconnected bool
	closed := make(chan error, 1)
	var mu sync.Mutex
	var app *catalog.App
	requestRestart := func() bool {
		mu.Lock()
		defer mu.Unlock()
		if restarting || app == nil {
			return false
		}
		restarting = true
		restart <- struct{}{}
		return true
	}
	var handler http.Handler
	defer func() {
		mu.Lock()
		running := app
		if disconnected {
			running = nil
		}
		mu.Unlock()
		if running != nil {
			result = errors.Join(result, running.Close())
		}
	}()
	open := func(workspace string, reuseDestination bool) error {
		mu.Lock()
		defer mu.Unlock()
		if app != nil {
			return fmt.Errorf("workspace is already open; reload to enter the library")
		}
		path, e := catalog.ValidateWorkspacePath(workspace)
		if e != nil {
			return e
		}
		next := cfg
		if !reuseDestination {
			for _, flag := range []string{"region", "bucket", "table"} {
				if cmd.Flags().Changed(flag) && cmd.Flags().Lookup(flag).Value.String() != "" && cmd.Flags().Lookup(flag).Value.String() != "-" {
					return fmt.Errorf("explicit cloud flags cannot be discarded; complete --bucket, --table and --region or restart without those flags")
				}
			}
			next.Region, next.Bucket, next.Table, next.Profile = "", "", "", ""
		}
		if webSetup || cmd.Flags().Changed("resume-after-restart") {
			if e = restoreDestination(cmd, &next, path); e != nil {
				return e
			}
		}
		next.Workspace = path
		workspace = path
		opts := catalog.Options{CatalogVersion: next.CatalogVersion, Workspace: workspace, DefaultProfile: next.Profile == "default", Region: next.Region, Bucket: next.Bucket, Table: next.Table, Library: next.Library, Prefix: next.Prefix}
		var cloud catalog.Cloud
		if next.Region != "" || next.Bucket != "" || next.Table != "" {
			if next.Region == "" || next.Bucket == "" || next.Table == "" {
				return fmt.Errorf("cloud mode requires --bucket, --table and --region together; complete the CLI flags or use terminal --configure")
			}
			var e error
			cloud, e = catalog.NewDestinationCloud(cmd.Context(), opts, next.Profile)
			if e != nil {
				return e
			}
		}
		opened, e := catalog.Open(cmd.Context(), opts, cloud)
		if e != nil {
			return e
		}
		if e = config.SaveLibraryConfig(config.DefaultDir(), &next); e != nil {
			_ = opened.Close()
			return e
		}
		cfg = next
		opened.EnableStorageSetup(func(o catalog.Options, profile string) error {
			// Workspace selection finishes before library requests are enabled.
			updated := next
			updated.CatalogVersion = o.CatalogVersion
			updated.Region, updated.Bucket, updated.Table, updated.Profile = o.Region, o.Bucket, o.Table, profile
			return config.SaveLibraryConfig(config.DefaultDir(), &updated)
		})
		app = opened
		handler = catalog.RestartHandler(host, app.Handler(host), requestRestart)
		handler = app.DisconnectHandler(host, handler, func() error {
			mu.Lock()
			defer mu.Unlock()
			if restarting {
				return fmt.Errorf("restart already requested")
			}
			saved, err := config.LoadLibraryConfig(config.DefaultDir())
			if err != nil {
				return fmt.Errorf("reading startup settings: %w", err)
			}
			// Another running instance may now own the startup preferences.
			if saved.Workspace != path {
				return fmt.Errorf("saved workspace changed; check other running instances")
			}
			reset := config.DefaultLibraryConfig()
			reset.Port, reset.SetupMode = next.Port, "web"
			return config.SaveLibraryConfig(config.DefaultDir(), &reset)
		}, func(err error) {
			mu.Lock()
			disconnected = true
			mu.Unlock()
			closed <- err
		})
		return nil
	}
	path := "/"
	if webSetup {
		workspace := cfg.Workspace
		if workspace == "" {
			home, e := os.UserHomeDir()
			if e != nil {
				return e
			}
			workspace = filepath.Join(home, "PhotoCopyLibrary")
		}
		savedDestination := ""
		if cfg.Bucket != "" || cfg.Region != "" || cfg.Table != "" {
			savedDestination = fmt.Sprintf("%s / %s (%s)", cfg.Bucket, cfg.Table, cfg.Region)
		}
		handler = catalog.SetupHandler(host, workspace, savedDestination, open)
		path = "/setup.html"
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), catalog.WorkspaceExplanation)
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Choose your workspace in web setup. No workspace has been opened or created yet.")
	} else {
		if err = open(cfg.Workspace, true); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Workspace: %s\n", cfg.Workspace)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		current := handler
		mu.Unlock()
		current.ServeHTTP(w, r)
	}), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Open the local app on the host:\nhttp://%s%s\n", host, path)
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Choices are remembered. Use --web for browser setup or --configure for terminal prompts.")
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	select {
	case err = <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-restart:
		restartRequested = true
	case result = <-closed:
	case <-cmd.Context().Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if e := server.Shutdown(shutdownCtx); e != nil {
		_ = server.Close()
	}
	err = <-serveErr
	if errors.Is(err, http.ErrServerClosed) {
		return result
	}
	return errors.Join(result, err)
}

func relaunchLibrary(port string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if _, err = strconv.Atoi(port); err != nil {
		return err
	}
	args := []string{"serve", "--resume-after-restart", "--port", port}
	child := exec.Command(executable, args...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err = child.Start(); err != nil {
		return fmt.Errorf("restart failed; launch the app from the terminal: %w", err)
	}
	return child.Process.Release()
}
