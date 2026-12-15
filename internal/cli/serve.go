package cli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/briandeitte/photo-copy/internal/catalog"
	"github.com/briandeitte/photo-copy/internal/config"
	"github.com/spf13/cobra"
)

func newServeCmd() *cobra.Command {
	provided := config.DefaultLibraryConfig()
	var reconfigure bool
	var createBucket, yes bool
	cmd := &cobra.Command{Use: "serve", Short: "Manage a local Takeout library, labels, and S3/DynamoDB migration", Long: "Manage Takeout imports, labels and selected migration batches.\nOn first use, missing settings are explained and requested in the terminal.\nChoices are remembered; flags override them and --configure reviews them.", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		provided.NewBucket = createBucket
		cfg, err := resolveLibraryConfig(cmd, provided, reconfigure)
		if err != nil {
			return err
		}
		if err = prepareLibraryBucket(cmd, &cfg, yes); err != nil {
			return err
		}

		opts := catalog.Options{Workspace: cfg.Workspace, Region: cfg.Region, Bucket: cfg.Bucket, Table: cfg.Table, Library: cfg.Library, Prefix: cfg.Prefix}

		if err = config.SaveLibraryConfig(config.DefaultDir(), &cfg); err != nil {
			return err
		}

		var cloud catalog.Cloud
		if opts.Bucket != "" || opts.Table != "" || opts.Region != "" {
			if opts.Bucket == "" || opts.Table == "" || opts.Region == "" {
				return fmt.Errorf("cloud mode requires --bucket, --table and --region together")
			}
			cloud, err = catalog.NewAWSCloud(cmd.Context(), opts.Region, opts.Bucket, opts.Table, opts.Library, cfg.Profile)
			if err != nil {
				return err
			}
		}
		app, err := catalog.Open(cmd.Context(), opts, cloud)
		if err != nil {
			return err
		}
		defer func() { _ = app.Close() }()
		app.EnableStorageSetup(func(o catalog.Options, profile string) error {
			next := cfg
			next.Bucket = o.Bucket
			next.Region = o.Region
			next.Table = o.Table
			next.Profile = profile
			return config.SaveLibraryConfig(config.DefaultDir(), &next)
		})

		listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.Port))
		if err != nil {
			return err
		}
		defer func() { _ = listener.Close() }()

		token := rand.Text()
		server := &http.Server{Handler: app.Handler(listener.Addr().String(), token), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}

		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Workspace: %s\nOpen this private launch URL on the host:\nhttp://%s/#%s\n", opts.Workspace, listener.Addr(), token)
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Startup choices are remembered. Run photo-copy serve --configure to change them.")
		serveErr := make(chan error, 1)
		go func() { serveErr <- server.Serve(listener) }()
		select {
		case err = <-serveErr:
		case <-cmd.Context().Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if shutdownErr := server.Shutdown(shutdownCtx); shutdownErr != nil {
				_ = server.Close()
			}
			err = <-serveErr
		}
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}}
	cmd.Flags().BoolVar(&createBucket, "create-bucket", false, "Create a private bucket with a random suffix using profile default; --bucket is the name prefix")
	cmd.Flags().BoolVar(&yes, "yes", false, "Confirm bucket creation in an unattended, fully specified invocation")
	cmd.Flags().BoolVar(&reconfigure, "configure", false, "Review and change remembered startup choices")
	cmd.Flags().StringVar(&provided.Workspace, "workspace", "", "Working directory for extracted media, labels and migration progress")
	cmd.Flags().StringVar(&provided.Library, "library", provided.Library, "Stable library ID, shared by devices using the same catalog")
	cmd.Flags().StringVar(&provided.Bucket, "bucket", "", "Existing S3 bucket, or name prefix with --create-bucket; empty selects local-only mode")
	cmd.Flags().StringVar(&provided.Table, "table", "", "Existing DynamoDB table with string PK and SK keys")
	cmd.Flags().StringVar(&provided.Region, "region", "", "AWS region for S3 and DynamoDB")
	cmd.Flags().StringVar(&provided.Prefix, "prefix", provided.Prefix, "S3 object prefix dedicated to this application")
	cmd.Flags().IntVar(&provided.Port, "port", provided.Port, "Local port; 0 chooses an available port")
	return cmd
}
