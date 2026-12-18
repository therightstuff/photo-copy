package cli

import (
	"fmt"
	"github.com/briandeitte/photo-copy/internal/config"
	"github.com/spf13/cobra"
)

func newServeCmd() *cobra.Command {
	provided := config.DefaultLibraryConfig()
	var reconfigure bool
	var createBucket, yes, webSetup, resume bool
	cmd := &cobra.Command{Use: "serve", Short: "Manage a local Takeout library, labels, and S3/DynamoDB migration", Long: "Manage Takeout imports, labels and selected migration batches.\nChoose web setup or terminal prompts on interactive startup.\nThe workspace stores catalog.db and extracted media/, not original Takeout ZIPs.\nChoices are remembered; --web opens setup in the browser and --configure uses prompts.", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if resume {
			for _, name := range []string{"catalog-version", "configure", "web", "workspace", "bucket", "region", "table", "library", "prefix", "create-bucket", "yes"} {
				if cmd.Flags().Changed(name) {
					return fmt.Errorf("--resume-after-restart only accepts --port")
				}
			}
			cfg, err := loadLibraryChoices(cmd, provided, false)
			if err != nil {
				return err
			}
			return serveLibrary(cmd, cfg, false)
		}
		provided.NewBucket = createBucket
		mode, err := chooseStartupMode(cmd, reconfigure, webSetup)
		if err != nil {
			return err
		}
		if mode == "web" {
			cfg, err := loadLibraryChoices(cmd, provided, true)
			if err != nil {
				return err
			}
			if cfg.Bucket == "-" || (cmd.Flags().Changed("bucket") && cfg.Bucket == "") {
				if cmd.Flags().Changed("region") || cmd.Flags().Changed("table") {
					return fmt.Errorf("local-only mode cannot combine with explicit --region or --table")
				}
				cfg.Bucket, cfg.Region, cfg.Table, cfg.Profile = "", "", "", ""
			}
			cfg.SetupMode = mode
			return serveLibrary(cmd, cfg, true)
		}
		cfg, err := resolveLibraryConfig(cmd, provided, reconfigure)
		if err != nil {
			return err
		}
		cfg.SetupMode = mode
		if err = prepareLibraryBucket(cmd, &cfg, yes); err != nil {
			return err
		}
		return serveLibrary(cmd, cfg, false)
	}}
	cmd.Flags().BoolVar(&resume, "resume-after-restart", false, "Resume the saved workspace after a browser restart")
	cmd.Flags().Lookup("resume-after-restart").Hidden = true
	cmd.Flags().BoolVar(&webSetup, "web", false, "Open web setup immediately, including workspace selection; no terminal prompts")
	cmd.Flags().BoolVar(&createBucket, "create-bucket", false, "Create a private bucket with a random suffix using profile default; --bucket is the name prefix")
	cmd.Flags().BoolVar(&yes, "yes", false, "Confirm bucket creation in an unattended, fully specified invocation")
	cmd.Flags().BoolVar(&reconfigure, "configure", false, "Review and change remembered startup choices")
	cmd.Flags().StringVar(&provided.Workspace, "workspace", "", "Empty/new folder or existing photo-copy workspace; app creates catalog.db and media/; keep ZIPs elsewhere")
	cmd.Flags().StringVar(&provided.Library, "library", provided.Library, "Stable library ID, shared by devices using the same catalog")
	cmd.Flags().StringVar(&provided.Bucket, "bucket", "", "Existing S3 bucket, or name prefix with --create-bucket; empty selects local-only mode")
	cmd.Flags().IntVar(&provided.CatalogVersion, "catalog-version", 2, "Migration format for new destinations (2 for s3-photo-gallery, 1 for legacy tables)")
	cmd.Flags().StringVar(&provided.Table, "table", "", "Existing DynamoDB table with string PK and SK keys")
	cmd.Flags().StringVar(&provided.Region, "region", "", "AWS region for S3 and DynamoDB")
	cmd.Flags().StringVar(&provided.Prefix, "prefix", provided.Prefix, "S3 object prefix dedicated to this application")
	cmd.Flags().IntVar(&provided.Port, "port", provided.Port, "Local port; 0 chooses an available port")
	return cmd
}
