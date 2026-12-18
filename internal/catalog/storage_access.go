package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
)

func callerAccount(ctx context.Context, client *sts.Client) (arn.ARN, error) {
	call, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	identity, err := client.GetCallerIdentity(call, &sts.GetCallerIdentityInput{})
	if err != nil {
		return arn.ARN{}, err
	}
	parsed, err := arn.Parse(aws.ToString(identity.Arn))
	if err != nil || parsed.AccountID == "" || parsed.AccountID != aws.ToString(identity.Account) {
		return arn.ARN{}, fmt.Errorf("AWS returned an invalid account identity")
	}
	return parsed, nil
}

// Check the same credentials used by the active connection or by web setup.
// GetCallerIdentity authenticates the caller without testing resource grants.
func (a *App) checkCredentials(w http.ResponseWriter, r *http.Request) {
	if a.storage == nil {
		http.Error(w, "Storage setup is unavailable", http.StatusServiceUnavailable)
		return
	}
	opts, cloud := a.storageSnapshot()
	var client *sts.Client
	profile := "default AWS profile"
	if cloud != nil {
		c, ok := cloud.(*AWSCloud)
		if !ok || c.identityClient == nil {
			http.Error(w, "The connected account cannot be checked here.", http.StatusServiceUnavailable)
			return
		}
		client = c.identityClient
		if !opts.DefaultProfile {
			profile = "connected AWS credentials"
		}
	} else {
		region := r.URL.Query().Get("region")
		if region != "" && !awsRegionName.MatchString(region) {
			http.Error(w, "Choose a valid AWS region.", http.StatusBadRequest)
			return
		}
		cfg, err := loadAWSConfig(r.Context(), region, "default")
		if err != nil {
			http.Error(w, "Could not load the default AWS profile. Configure it on this computer and try again.", http.StatusBadRequest)
			return
		}
		if cfg.Region == "" {
			cfg.Region = "us-east-1"
		}
		client = sts.NewFromConfig(cfg)
	}
	identity, err := callerAccount(r.Context(), client)
	if err != nil {
		// Credential providers can include command output and sensitive data in errors.
		http.Error(w, "Could not verify the "+profile+". Check your AWS sign-in, region and network connection, then try again.", http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]string{"account": identity.AccountID, "profile": profile})
}

var awsRegionName = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]+)+-[0-9]+$`)
var roleName = regexp.MustCompile(`^[a-zA-Z0-9+=,.@_-]{1,64}$`)

const defaultBackupRole = "AWSBackupDefaultServiceRole"

// Resolve the IAM path from the actual account, including custom role paths.
func (a *App) backupRole(w http.ResponseWriter, r *http.Request) {
	c, ok := a.cloudClient().(*AWSCloud)
	if a.storage == nil || !ok || c.roles == nil {
		http.Error(w, "Connect a DynamoDB table first.", http.StatusConflict)
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		name = defaultBackupRole
	}
	if !roleName.MatchString(name) {
		http.Error(w, "Enter the IAM role name without its path.", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	out, err := c.roles.GetRole(ctx, &iam.GetRoleInput{RoleName: aws.String(name)})
	if err != nil {
		var api smithy.APIError
		switch {
		case errors.As(err, &api) && api.ErrorCode() == "NoSuchEntity":
			http.Error(w, "No role named "+name+" was found. Set up the default role in AWS Backup or choose a different role.", http.StatusNotFound)
		case isDenied(err):
			http.Error(w, "AWS denied the role lookup. Ask for iam:GetRole on the backup role or use an existing role ARN.", http.StatusForbidden)
		default:
			http.Error(w, "Could not look up the backup role. Check AWS credentials and try again.", http.StatusBadGateway)
		}
		return
	}
	if out.Role == nil || aws.ToString(out.Role.RoleName) != name || aws.ToString(out.Role.Arn) == "" {
		http.Error(w, "AWS did not return the requested role.", http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]string{"name": name, "arn": *out.Role.Arn})
}
