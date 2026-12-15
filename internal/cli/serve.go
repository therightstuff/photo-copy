package cli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/briandeitte/photo-copy/internal/catalog"
	"github.com/spf13/cobra"
)

func newServeCmd() *cobra.Command {
	var opts catalog.Options
	var port int
	cmd := &cobra.Command{Use: "serve", Short: "Manage a local Takeout library, labels, and S3/DynamoDB migration", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if port < 0 || port > 65535 {
			return fmt.Errorf("port must be between 0 and 65535")
		}
		if opts.Workspace == "" {
			dir, err := os.UserConfigDir()
			if err != nil {
				return err
			}
			opts.Workspace = filepath.Join(dir, "photo-copy", "library")
		}
		workspace, err := filepath.Abs(opts.Workspace)
		if err != nil {
			return err
		}
		opts.Workspace = workspace
		var cloud catalog.Cloud
		if opts.Bucket != "" || opts.Table != "" || opts.Region != "" {
			if opts.Bucket == "" || opts.Table == "" || opts.Region == "" {
				return fmt.Errorf("cloud mode requires --bucket, --table and --region together")
			}
			cloud, err = catalog.NewAWSCloud(cmd.Context(), opts.Region, opts.Bucket, opts.Table, opts.Library)
			if err != nil {
				return err
			}
		}
		app, err := catalog.Open(cmd.Context(), opts, cloud)
		if err != nil {
			return err
		}
		defer func() { _ = app.Close() }()
		listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			return err
		}
		token := rand.Text()
		server := &http.Server{Handler: app.Handler(listener.Addr().String(), token), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}

		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Workspace: %s\nOpen this private launch URL on the host:\nhttp://%s/#%s\n", opts.Workspace, listener.Addr(), token)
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
	cmd.Flags().StringVar(&opts.Workspace, "workspace", "", "Private host workspace for media and the local catalog")
	cmd.Flags().StringVar(&opts.Library, "library", "personal", "Stable library ID, shared by devices using the same catalog")
	cmd.Flags().StringVar(&opts.Bucket, "bucket", "", "Existing private S3 bucket (omit cloud flags for offline use)")
	cmd.Flags().StringVar(&opts.Table, "table", "", "Existing DynamoDB table with string PK and SK keys")
	cmd.Flags().StringVar(&opts.Region, "region", "", "AWS region for S3 and DynamoDB")
	cmd.Flags().StringVar(&opts.Prefix, "prefix", "photo-copy", "S3 object prefix dedicated to this application")
	cmd.Flags().IntVar(&port, "port", 8787, "Local port; 0 chooses an available port")
	return cmd
}
