package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/briandeitte/photo-copy/internal/catalog"
	"github.com/briandeitte/photo-copy/internal/config"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type terminalIO struct {
	io.Reader
	io.Writer
}
type setupTerminal struct {
	terminal *term.Terminal
	fd       int
	state    *term.State
	input    *os.File
	stop     func() bool
}

func newSetupTerminal(cmd *cobra.Command) (*setupTerminal, error) {
	input, ok := cmd.InOrStdin().(*os.File)
	if !ok || !term.IsTerminal(int(input.Fd())) {
		return nil, fmt.Errorf("setup needs a terminal; run 'photo-copy serve --configure' interactively, or supply --workspace PATH and any required --bucket, --table and --region flags (see 'photo-copy serve --help')")
	}
	fd := int(input.Fd())
	inputPath := input.Name()
	if runtime.GOOS == "windows" {
		inputPath = "CONIN$"
	}
	ownedInput, err := os.Open(inputPath)
	if err != nil {
		return nil, err
	}
	state, err := term.MakeRaw(fd)
	if err != nil {
		_ = ownedInput.Close()
		return nil, err
	}
	terminal := term.NewTerminal(terminalIO{ownedInput, cmd.OutOrStdout()}, "")
	if width, height, err := term.GetSize(fd); err == nil && width > 0 && height > 0 {
		_ = terminal.SetSize(width, height)
	}
	stop := context.AfterFunc(cmd.Context(), func() { _ = ownedInput.Close() })
	return &setupTerminal{terminal: terminal, fd: fd, state: state, input: ownedInput, stop: stop}, nil
}
func (s *setupTerminal) close() error {
	s.stop()
	restoreErr := term.Restore(s.fd, s.state)
	closeErr := s.input.Close()
	if errors.Is(closeErr, os.ErrClosed) {
		closeErr = nil
	}
	return errors.Join(restoreErr, closeErr)
}
func (s *setupTerminal) ask(label, explanation, current string) (string, error) {
	if _, err := fmt.Fprintln(s.terminal, explanation); err != nil {
		return "", err
	}
	prompt := label
	if current != "" {
		prompt += " [" + current + "]"
	}
	s.terminal.SetPrompt(prompt + ": ")
	answer, err := s.terminal.ReadLine()
	if err != nil {
		return "", fmt.Errorf("setup canceled; configuration was not changed: %w", err)
	}
	answer = strings.TrimSpace(answer)
	if answer == "" {
		answer = current
	}
	return answer, nil
}

func resolveLibraryConfig(cmd *cobra.Command, provided config.LibraryConfig, reconfigure bool) (cfg config.LibraryConfig, err error) {
	cfg, err = loadLibraryChoices(cmd, provided, reconfigure)
	if err != nil {
		return cfg, err
	}

	var session *setupTerminal
	defer func() {
		if session != nil {
			err = errors.Join(err, session.close())
		}
	}()
	ask := func(name, label, explanation string, value *string, required bool) error {
		if cmd.Flags().Changed(name) {
			return nil
		}
		if !reconfigure && (!required || *value != "") {
			return nil
		}
		if err := cmd.Context().Err(); err != nil {
			return err
		}
		if session == nil {
			var e error
			session, e = newSetupTerminal(cmd)
			if e != nil {
				return e
			}
		}
		for {
			answer, e := session.ask(label, explanation, *value)
			if e != nil {
				return e
			}
			if required && answer == "" {
				_, _ = fmt.Fprintln(session.terminal, label+" is required.")
				continue
			}
			*value = answer
			return nil
		}
	}
	cfg.NewBucket = provided.NewBucket
	firstRun := cfg.Workspace == ""
	if firstRun && !cmd.Flags().Changed("workspace") {
		// A default is offered for confirmation, never silently selected for first use.
		home, e := os.UserHomeDir()
		if e != nil {
			return cfg, e
		}
		cfg.Workspace = filepath.Join(home, "PhotoCopyLibrary")
		reconfigureWorkspace := reconfigure
		reconfigure = true
		e = ask("workspace", "Workspace directory", catalog.WorkspaceExplanation, &cfg.Workspace, true)
		reconfigure = reconfigureWorkspace
		if e != nil {
			return cfg, e
		}
	} else if e := ask("workspace", "Workspace directory", catalog.WorkspaceExplanation, &cfg.Workspace, true); e != nil {
		return cfg, e
	}
	if cfg.Workspace == "" {
		return cfg, fmt.Errorf("workspace is required; run 'photo-copy serve --configure' or pass --workspace PATH")
	}
	cfg.Workspace, err = catalog.ValidateWorkspacePath(cfg.Workspace)
	if err != nil {
		return cfg, err
	}
	if err = restoreDestination(cmd, &cfg, cfg.Workspace); err != nil {
		return cfg, err
	}
	if !cfg.NewBucket && (reconfigure || (firstRun && cfg.Bucket == "" && cfg.Table == "" && cfg.Region == "")) {
		// A blank bucket explicitly selects offline organization; no AWS access follows.
		if !cmd.Flags().Changed("bucket") {
			if session == nil {
				session, err = newSetupTerminal(cmd)
				if err != nil {
					return cfg, err
				}
			}
			cfg.Bucket, err = session.ask("S3 bucket (blank for local-only)", "To migrate media, enter an existing private S3 bucket name (without s3://), or type new to create a private bucket using your default AWS profile. Leave blank on first setup to organize locally; enter '-' to disable a saved cloud destination. AWS credentials stay in your host AWS profile.", cfg.Bucket)
			if err != nil {
				return cfg, err
			}
		}
	}
	if !cmd.Flags().Changed("bucket") && cfg.Bucket == "new" {
		cfg.NewBucket = true
		cfg.Bucket = ""
	}
	if cfg.NewBucket {
		if !cmd.Flags().Changed("bucket") {
			if session == nil {
				session, err = newSetupTerminal(cmd)
				if err != nil {
					return cfg, fmt.Errorf("supply --bucket PREFIX when using --create-bucket without a terminal: %w", err)
				}
			}
			cfg.Bucket, err = session.ask("New bucket name prefix", "Use 3–38 lowercase letters, digits or hyphens. A random suffix prevents collisions with existing buckets.", "photo-copy-media")
			if err != nil {
				return cfg, err
			}
		}
		if cfg.Bucket == "" || cfg.Bucket == "-" {
			return cfg, fmt.Errorf("--create-bucket requires a non-empty --bucket name prefix")
		}
	}

	if cfg.Bucket == "-" || (cfg.Bucket == "" && cmd.Flags().Changed("bucket")) {
		if cmd.Flags().Changed("region") || cmd.Flags().Changed("table") {
			return cfg, fmt.Errorf("local-only mode cannot combine with explicit --region or --table")
		}
		cfg.Bucket = ""
		cfg.Region = ""
		cfg.Table = ""
	}
	if cfg.Bucket != "" || cfg.Table != "" || cfg.Region != "" {
		if err = ask("bucket", "S3 bucket", "Enter the existing private destination bucket's name, without a URL.", &cfg.Bucket, true); err != nil {
			return cfg, err
		}
		if err = ask("region", "AWS region", "Enter the region containing your S3 bucket and DynamoDB catalog, for example us-east-1.", &cfg.Region, true); err != nil {
			return cfg, err
		}
		if err = ask("table", "DynamoDB table", "Enter the existing catalog table name. New destinations default to v2 for s3-photo-gallery. Use --catalog-version 1 for legacy tables.", &cfg.Table, true); err != nil {
			return cfg, err
		}
	}
	if reconfigure {
		if err = ask("library", "Library name", "A stable name for this library, shared across devices using the same cloud catalog.", &cfg.Library, false); err != nil {
			return cfg, err
		}
		if err = ask("prefix", "S3 prefix", "A dedicated prefix for this application's S3 objects. A different cloud destination needs a different workspace.", &cfg.Prefix, false); err != nil {
			return cfg, err
		}
		if !cmd.Flags().Changed("port") {
			if session == nil {
				session, err = newSetupTerminal(cmd)
				if err != nil {
					return cfg, err
				}
			}
			for {
				value, e := session.ask("Local port", "The local web interface uses this port. Use 0 to choose a free port each time.", strconv.Itoa(cfg.Port))
				if e != nil {
					return cfg, e
				}
				port, e := strconv.Atoi(value)
				if e == nil && port >= 0 && port <= 65535 {
					cfg.Port = port
					break
				}
				_, _ = fmt.Fprintln(session.terminal, "Enter an integer between 0 and 65535.")
			}
		}
	}

	if cfg.Port < 0 || cfg.Port > 65535 {
		return cfg, fmt.Errorf("port must be between 0 and 65535")
	}

	if cfg.Library == "" || len(cfg.Library) > 100 || strings.ContainsAny(cfg.Library, "\r\n/") {
		return cfg, fmt.Errorf("library must be 1–100 bytes without slashes or newlines")
	}
	if (cfg.Bucket != "" || cfg.Table != "" || cfg.Region != "") && (cfg.Bucket == "" || cfg.Table == "" || cfg.Region == "") {
		return cfg, fmt.Errorf("cloud mode requires --bucket, --table and --region together; run 'photo-copy serve --configure' to complete setup")
	}
	return cfg, nil
}

func loadLibraryChoices(cmd *cobra.Command, provided config.LibraryConfig, reconfigure bool) (cfg config.LibraryConfig, err error) {
	cfg = config.DefaultLibraryConfig()
	saved, loadErr := config.LoadLibraryConfig(config.DefaultDir())
	if loadErr == nil {
		cfg = *saved
	} else if !errors.Is(loadErr, config.ErrNotConfigured) {
		var syntaxErr *json.SyntaxError
		var typeErr *json.UnmarshalTypeError
		if !reconfigure || (!errors.As(loadErr, &syntaxErr) && !errors.As(loadErr, &typeErr)) {
			return cfg, fmt.Errorf("loading library configuration (use --configure to replace malformed settings): %w", loadErr)
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Saved settings are malformed. Setup will replace them only after valid choices are complete.")
	}
	for name, pair := range map[string][2]*string{
		"workspace": {&cfg.Workspace, &provided.Workspace}, "library": {&cfg.Library, &provided.Library}, "prefix": {&cfg.Prefix, &provided.Prefix}, "region": {&cfg.Region, &provided.Region}, "bucket": {&cfg.Bucket, &provided.Bucket}, "table": {&cfg.Table, &provided.Table},
	} {
		if cmd.Flags().Changed(name) {
			*pair[0] = *pair[1]
		}
	}
	switch {
	case cmd.Flags().Changed("catalog-version"):
		cfg.CatalogVersion = provided.CatalogVersion
	case saved != nil && cfg.Table != saved.Table:
		cfg.CatalogVersion = 2
	case cfg.CatalogVersion == 0:
		cfg.CatalogVersion = 2
		if saved != nil && saved.Table != "" {
			cfg.CatalogVersion = 1
		}
	}
	if cfg.CatalogVersion != 1 && cfg.CatalogVersion != 2 {
		return cfg, fmt.Errorf("--catalog-version must be 1 or 2")
	}
	if cmd.Flags().Changed("port") {
		cfg.Port = provided.Port
	}
	if (cfg.Port < 0 || cfg.Port > 65535) && (!reconfigure || cmd.Flags().Changed("port")) {
		return cfg, fmt.Errorf("port must be between 0 and 65535; use --configure or pass --port to correct it")
	}
	if cmd.Flags().Changed("workspace") && cfg.Workspace == "" {
		return cfg, fmt.Errorf("workspace cannot be empty; use --configure to choose a directory")
	}

	return cfg, nil
}

// Restore before terminal prompts or opening the web workspace. Explicit
// flags still go through the store's destination mismatch checks.
func restoreDestination(cmd *cobra.Command, cfg *config.LibraryConfig, path string) error {
	saved, profile, err := catalog.WorkspaceDestination(path)
	if err != nil || saved == nil {
		return err
	}
	if !cmd.Flags().Changed("library") {
		cfg.Library = saved.Library
	}
	if !cmd.Flags().Changed("prefix") {
		cfg.Prefix = saved.Prefix
	}
	if cfg.NewBucket || (cmd.Flags().Changed("bucket") && (cfg.Bucket == "-" || cfg.Bucket == "")) {
		return nil
	}
	if saved.Bucket == "" && (cmd.Flags().Changed("bucket") || cmd.Flags().Changed("region") || cmd.Flags().Changed("table")) {
		return nil
	}
	if profile != nil {
		cfg.Profile = *profile
	} else if cfg.Bucket != saved.Bucket || cfg.Table != saved.Table {
		cfg.Profile = ""
	}
	if !cmd.Flags().Changed("region") {
		cfg.Region = saved.Region
	}
	if !cmd.Flags().Changed("bucket") {
		cfg.Bucket = saved.Bucket
	}
	if !cmd.Flags().Changed("table") {
		cfg.Table = saved.Table
	}
	if saved.Table != "" && !cmd.Flags().Changed("catalog-version") {
		cfg.CatalogVersion = saved.CatalogVersion
	}
	return nil
}
