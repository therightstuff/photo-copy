package cli

import (
	"fmt"
	"strings"

	"github.com/briandeitte/photo-copy/internal/catalog"
	"github.com/briandeitte/photo-copy/internal/config"
	"github.com/spf13/cobra"
)

func prepareLibraryBucket(cmd *cobra.Command, cfg *config.LibraryConfig, yes bool) error {
	if !cfg.NewBucket {
		if yes {
			return fmt.Errorf("--yes is only valid when creating a new bucket")
		}
		if cfg.Bucket != "" && (cmd.Flags().Changed("bucket") || cmd.Flags().Changed("configure")) {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Existing bucket requirements (startup does not change or verify bucket policies; the web Storage setup can check them):")
			for _, requirement := range catalog.BucketRequirements {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), " - "+requirement)
			}
		}
		return nil
	}
	if !yes {
		input, err := newSetupTerminal(cmd)
		if err != nil {
			return fmt.Errorf("bucket creation needs interactive confirmation or --yes with --create-bucket and all required flags: %w", err)
		}
		if err = input.close(); err != nil {
			return err
		}
	}
	provisioner, err := catalog.NewBucketSetup(cmd.Context(), cfg.Region)
	if err != nil {
		return err
	}
	plan, err := provisioner.Plan(cmd.Context(), cfg.Bucket, true)
	if err != nil {
		return err
	}
	opts := catalog.Options{CatalogVersion: cfg.CatalogVersion, Workspace: cfg.Workspace, Library: cfg.Library, Prefix: cfg.Prefix, Region: cfg.Region, Bucket: plan.Name, Table: cfg.Table}
	if err = catalog.CheckWorkspaceDestination(opts); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Create bucket %s in %s, AWS account %s, using profile default.\n", plan.Name, plan.Region, plan.Account)
	for _, requirement := range catalog.BucketRequirements {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), " - "+requirement)
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), "AWS storage, requests and verification downloads are billable. Versioning retains older copies and increases storage usage. No completed media is automatically expired or archived.")
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), catalog.StorageAccessNotice)
	if cfg.CatalogVersion == 2 {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "We recommend s3-photo-gallery to browse and manage your v2 library in place. https://github.com/industrial-curiosity/s3-photo-gallery")
	}
	if !yes {
		session, e := newSetupTerminal(cmd)
		if e != nil {
			return e
		}
		answer, askErr := session.ask("Type create to confirm", "No resource has been created yet. Any other answer cancels.", "")
		closeErr := session.close()
		if askErr != nil {
			return askErr
		}
		if closeErr != nil {
			return closeErr
		}
		if strings.TrimSpace(answer) != "create" {
			return fmt.Errorf("bucket creation canceled; startup settings were not changed")
		}
	}
	cloud, err := catalog.NewDestinationCloud(cmd.Context(), opts, "default")
	if err != nil {
		return err
	}
	if err = cloud.ValidateCatalog(cmd.Context()); err != nil {
		return err
	}

	if err = provisioner.Create(cmd.Context(), plan); err != nil {
		return err
	}
	if err = provisioner.Check(cmd.Context(), plan); err != nil {
		return fmt.Errorf("bucket %s was created, but verification failed; finish its settings using the existing-bucket checklist and select it afterward: %w", plan.Name, err)
	}
	cfg.Bucket = plan.Name
	cfg.Profile = "default"
	cfg.NewBucket = false
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Bucket configured and verified. Its name and default-profile selection will be remembered.")
	return nil
}
