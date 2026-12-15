package cli

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/briandeitte/photo-copy/internal/config"
	"github.com/briandeitte/photo-copy/internal/flickr"
	"github.com/briandeitte/photo-copy/internal/icloud"
	"github.com/spf13/cobra"
)

func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Configure API credentials",
	}

	cmd.AddCommand(newConfigFlickrCmd())
	cmd.AddCommand(newConfigGoogleCmd())
	cmd.AddCommand(newConfigS3Cmd())
	cmd.AddCommand(newConfigICloudCmd())
	return cmd
}

func newConfigFlickrCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "flickr",
		Short: "Set up Flickr API credentials",
		RunE: func(cmd *cobra.Command, args []string) error {
			reader := bufio.NewReader(os.Stdin)

			fmt.Println("Flickr API Setup")
			fmt.Println("Get your API key at: https://www.flickr.com/services/apps/create/")
			fmt.Println()

			apiKey, err := promptUser(reader, "API Key: ")
			if err != nil {
				return err
			}

			apiSecret, err := promptUser(reader, "API Secret: ")
			if err != nil {
				return err
			}

			if apiKey == "" || apiSecret == "" {
				return fmt.Errorf("API key and secret are required")
			}

			cfg := &config.FlickrConfig{
				APIKey:    apiKey,
				APISecret: apiSecret,
			}

			configDir := config.DefaultDir()
			if err := config.SaveFlickrConfig(configDir, cfg); err != nil {
				return fmt.Errorf("saving config: %w", err)
			}

			fmt.Println("\nStarting OAuth authorization...")
			reqToken, reqSecret, authURL, err := flickr.GetRequestToken(cfg)
			if err != nil {
				return fmt.Errorf("getting request token: %w", err)
			}

			fmt.Printf("\nOpen this URL in your browser:\n%s\n\n", authURL)
			verifier, err := promptUser(reader, "Enter the verification code: ")
			if err != nil {
				return err
			}

			accessToken, accessSecret, err := flickr.ExchangeToken(cfg, reqToken, reqSecret, verifier)
			if err != nil {
				return fmt.Errorf("exchanging token: %w", err)
			}

			cfg.OAuthToken = accessToken
			cfg.OAuthTokenSecret = accessSecret

			if err := config.SaveFlickrConfig(configDir, cfg); err != nil {
				return fmt.Errorf("saving config with tokens: %w", err)
			}

			fmt.Println("Flickr OAuth complete! Credentials saved.")
			return nil
		},
	}
}

func newConfigS3Cmd() *cobra.Command {
	return &cobra.Command{
		Use:   "s3",
		Short: "Set up S3 credentials",
		RunE: func(cmd *cobra.Command, args []string) error {
			reader := bufio.NewReader(os.Stdin)
			configDir := config.DefaultDir()

			fmt.Println("S3 Credential Setup")
			fmt.Println()

			home, _ := os.UserHomeDir()
			awsCredsPath := filepath.Join(home, ".aws", "credentials")
			if _, err := os.Stat(awsCredsPath); err == nil {
				useExisting, err := promptYesNo(reader, "Found existing AWS credentials at ~/.aws/credentials. Use these? (y/n): ")
				if err != nil {
					return err
				}

				if useExisting {
					cfg, err := config.ReadAWSCredentials(awsCredsPath)
					if err != nil {
						fmt.Printf("Warning: could not read AWS credentials: %v\n", err)
						fmt.Println("Falling back to manual entry.")
					} else {
						region, err := promptUser(reader, "AWS Region (e.g., us-east-1): ")
						if err != nil {
							return err
						}
						if region == "" {
							region = "us-east-1"
						}
						cfg.Region = region

						if err := config.SaveS3Config(configDir, cfg); err != nil {
							return fmt.Errorf("saving config: %w", err)
						}
						fmt.Printf("\nS3 credentials saved to %s\n", configDir)
						return nil
					}
				}
			}

			accessKey, err := promptUser(reader, "AWS Access Key ID: ")
			if err != nil {
				return err
			}

			secretKey, err := promptUser(reader, "AWS Secret Access Key: ")
			if err != nil {
				return err
			}

			region, err := promptUser(reader, "AWS Region (e.g., us-east-1): ")
			if err != nil {
				return err
			}
			if region == "" {
				region = "us-east-1"
			}

			if accessKey == "" || secretKey == "" {
				return fmt.Errorf("access key and secret key are required")
			}

			cfg := &config.S3Config{
				AccessKeyID:     accessKey,
				SecretAccessKey: secretKey,
				Region:          region,
			}

			if err := config.SaveS3Config(configDir, cfg); err != nil {
				return fmt.Errorf("saving config: %w", err)
			}

			fmt.Printf("\nS3 credentials saved to %s\n", configDir)
			return nil
		},
	}
}

func newConfigICloudCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "icloud",
		Short: "Set up iCloud credentials and authenticate (required for downloads only)",
		RunE: func(cmd *cobra.Command, args []string) error {
			reader := bufio.NewReader(os.Stdin)

			fmt.Println("iCloud Setup (for downloads)")
			fmt.Println("Upload does not require this step — just install osxphotos and run 'photo-copy icloud upload'.")
			fmt.Println()

			// Check icloudpd is installed
			icloudpdPath, err := icloud.FindTool("icloudpd", "PHOTO_COPY_ICLOUDPD_PATH")
			if err != nil {
				return err
			}
			fmt.Printf("Found icloudpd at: %s\n", icloudpdPath)

			// Check osxphotos (optional)
			if osxphotosPath, err := icloud.FindTool("osxphotos", "PHOTO_COPY_OSXPHOTOS_PATH"); err == nil {
				fmt.Printf("Found osxphotos at: %s\n", osxphotosPath)
			} else {
				fmt.Println("Warning: osxphotos not found. Upload to iCloud will not be available.")
				fmt.Println("Install a trusted osxphotos on PATH, or set PHOTO_COPY_OSXPHOTOS_PATH to a verified absolute executable.")
			}
			fmt.Println()

			appleID, err := promptUser(reader, "Apple ID (email): ")
			if err != nil {
				return err
			}

			if appleID == "" {
				return fmt.Errorf("apple ID is required")
			}

			configDir := config.DefaultDir()
			cookieDir := filepath.Join(configDir, "icloud-cookies")
			if err := os.MkdirAll(cookieDir, 0700); err != nil {
				return fmt.Errorf("creating cookie directory: %w", err)
			}

			cfg := &config.ICloudConfig{
				AppleID:   appleID,
				CookieDir: cookieDir,
			}

			if err := config.SaveICloudConfig(configDir, cfg); err != nil {
				return fmt.Errorf("saving config: %w", err)
			}

			fmt.Println("\nStarting icloudpd authentication (2FA required)...")
			fmt.Println("Follow the prompts to complete authentication.")
			fmt.Println()

			authCmd := exec.CommandContext(cmd.Context(), icloudpdPath,
				"--username", appleID,
				"--cookie-directory", cookieDir,
				"--auth-only",
			)
			authCmd.Stdin = os.Stdin
			authCmd.Stdout = os.Stdout
			authCmd.Stderr = os.Stderr

			if err := authCmd.Run(); err != nil {
				return fmt.Errorf("icloudpd authentication failed: %w", err)
			}

			fmt.Println("\niCloud authentication complete! Credentials saved.")
			fmt.Println("Session cookies are valid for approximately 2 months.")
			fmt.Println("Re-run 'photo-copy config icloud' when they expire.")
			return nil
		},
	}
}

func newConfigGoogleCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "google",
		Short: "Set up Google OAuth credentials (required for uploads only)",
		RunE: func(cmd *cobra.Command, args []string) error {
			reader := bufio.NewReader(os.Stdin)

			fmt.Println("Google OAuth Setup (for uploads to Google Photos)")
			fmt.Println()
			fmt.Println("Steps:")
			fmt.Println("  1. Go to https://console.cloud.google.com/apis/credentials")
			fmt.Println("  2. Create a project if you don't have one")
			fmt.Println("  3. If needed, click to configure the OAuth consent screen")
			fmt.Println("  4. If you see 'Google Auth Platform not configured yet', click 'Get Started':")
			fmt.Println("     - Enter an app name (e.g. 'photo-copy') and your email")
			fmt.Println("     - For Audience, select 'External'")
			fmt.Println("     - Finish, then go to 'Audience' and click 'Publish App'")
			fmt.Println("       (this prevents OAuth tokens from expiring every 7 days)")
			fmt.Println("     - Go back to the Credentials page")
			fmt.Println("  5. Click '+ CREATE CREDENTIALS' > 'OAuth client ID'")
			fmt.Println("  6. Select 'Desktop app' as the application type, then click Create")
			fmt.Println("  7. Copy the Client ID and Client Secret shown in the dialog")
			fmt.Println("  8. Enable the Photos Library API at:")
			fmt.Println("     https://console.cloud.google.com/apis/library/photoslibrary.googleapis.com")
			fmt.Println()

			clientID, err := promptUser(reader, "Client ID: ")
			if err != nil {
				return err
			}

			clientSecret, err := promptUser(reader, "Client Secret: ")
			if err != nil {
				return err
			}

			if clientID == "" || clientSecret == "" {
				return fmt.Errorf("client ID and secret are required")
			}

			cfg := &config.GoogleConfig{
				ClientID:     clientID,
				ClientSecret: clientSecret,
			}

			configDir := config.DefaultDir()
			if err := config.SaveGoogleConfig(configDir, cfg); err != nil {
				return fmt.Errorf("saving config: %w", err)
			}

			// Remove any existing token so the next upload triggers a fresh OAuth flow
			if err := config.RemoveGoogleToken(configDir); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("removing old token: %w", err)
			}

			fmt.Printf("\nGoogle credentials saved to %s\n", configDir)
			fmt.Println("These credentials are used for uploading to Google Photos.")
			fmt.Println("To download photos/videos, use Google Takeout and then 'photo-copy google download'.")
			return nil
		},
	}
}
