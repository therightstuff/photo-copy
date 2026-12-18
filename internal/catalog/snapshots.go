package catalog

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/service/backup"
	bt "github.com/aws/aws-sdk-go-v2/service/backup/types"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
)

type snapshotRequest struct {
	Confirmed bool   `json:"confirmed"`
	Table     string `json:"table"`
	Region    string `json:"region"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Vault     string `json:"vault"`
	Role      string `json:"role"`
	Day       int    `json:"day"`
	Retain    int64  `json:"retain"`
	ColdAfter int64  `json:"coldAfter"`
}

var snapshotName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{3,255}$`)
var vaultName = regexp.MustCompile(`^[a-zA-Z0-9_-]{2,50}$`)

func (s snapshotRequest) validate(o Options) error {
	if !s.Confirmed || s.Table != o.Table || s.Region != o.Region {
		return fmt.Errorf("confirm the connected table and region")
	}
	switch s.Kind {
	case "manual":
		if !snapshotName.MatchString(s.Name) {
			return fmt.Errorf("use 3–255 letters, digits, periods, underscores or hyphens for the snapshot name")
		}
	case "monthly":
		if !vaultName.MatchString(s.Vault) || s.Day < 1 || s.Day > 28 || s.Retain < 1 || s.Retain > 36500 {
			return fmt.Errorf("choose a vault, monthly day 1–28 and retention of 1–36500 days")
		}
		if s.ColdAfter < 0 || s.ColdAfter > 0 && s.ColdAfter > s.Retain-90 {
			return fmt.Errorf("keep snapshots for at least 90 days after moving to cold storage")
		}
		role, err := arn.Parse(s.Role)
		if err != nil || role.Service != "iam" || role.Region != "" || !strings.HasPrefix(role.Resource, "role/") || len(role.Resource) <= 5 {
			return fmt.Errorf("enter the AWS Backup service role ARN")
		}
	default:
		return fmt.Errorf("choose a manual or monthly snapshot")
	}
	return nil
}

func (a *App) snapshot(w http.ResponseWriter, r *http.Request) {
	var req snapshotRequest
	if !decode(w, r, &req) {
		return
	}
	if !a.gate.TryLock() {
		http.Error(w, "Another operation is running", http.StatusConflict)
		return
	}
	defer a.gate.Unlock()
	opts, cloud := a.storageSnapshot()
	c, ok := cloud.(*AWSCloud)
	if !ok || a.storage == nil || opts.Table == "" {
		http.Error(w, "Connect a DynamoDB table first", http.StatusConflict)
		return
	}
	if err := req.validate(opts); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	table, err := c.validatedTable(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	var identifier string
	if req.Kind == "manual" {
		identifier, err = c.manualSnapshot(ctx, req.Name)
	} else {
		identifier, err = c.monthlySnapshots(ctx, aws.ToString(table.TableArn), req)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	message := "Monthly plan assigned to " + req.Table + ". Check AWS Backup for job results."
	if req.Kind == "manual" {
		message = "Snapshot requested. Check DynamoDB for availability."
	}
	writeJSON(w, map[string]string{"message": message, "identifier": identifier})
}

func (c *AWSCloud) manualSnapshot(ctx context.Context, name string) (string, error) {
	// CreateBackup has no idempotency token. Do not retry a lost response.
	out, err := c.ddb.CreateBackup(ctx, &dynamodb.CreateBackupInput{TableName: aws.String(c.table), BackupName: aws.String(name)}, func(o *dynamodb.Options) { o.Retryer = aws.NopRetryer{} })
	if err != nil {
		return "", fmt.Errorf("snapshot %s unconfirmed; check DynamoDB backups before retrying: %w", name, err)
	}
	if out.BackupDetails == nil || out.BackupDetails.BackupArn == nil {
		return "", fmt.Errorf("missing snapshot confirmation; check DynamoDB backups before retrying")
	}
	return *out.BackupDetails.BackupArn, nil
}

func (c *AWSCloud) monthlySnapshots(ctx context.Context, table string, s snapshotRequest) (string, error) {
	target, err := arn.Parse(table)
	if err != nil || target.Service != "dynamodb" || target.Region != s.Region || target.Resource != "table/"+s.Table || target.AccountID == "" {
		return "", fmt.Errorf("could not verify the connected table ARN")
	}
	role, err := arn.Parse(s.Role)
	if err != nil || target.AccountID != role.AccountID || target.Partition != role.Partition {
		return "", fmt.Errorf("the backup role must belong to the table account")
	}
	region, err := c.backups.DescribeRegionSettings(ctx, &backup.DescribeRegionSettingsInput{})
	if err != nil {
		return "", fmt.Errorf("check AWS Backup settings: %w", err)
	}
	if !region.ResourceTypeOptInPreference["DynamoDB"] {
		return "", fmt.Errorf("enable DynamoDB in AWS Backup settings for %s first", s.Region)
	}
	lifecycle := &bt.Lifecycle{DeleteAfterDays: aws.Int64(s.Retain)}
	if s.ColdAfter > 0 {
		if !region.ResourceTypeManagementPreference["DynamoDB"] {
			return "", fmt.Errorf("cold storage requires advanced DynamoDB backup features in %s", s.Region)
		}
		lifecycle.MoveToColdStorageAfterDays = aws.Int64(s.ColdAfter)
	}
	if _, err = c.backups.DescribeBackupVault(ctx, &backup.DescribeBackupVaultInput{BackupVaultName: aws.String(s.Vault)}); err != nil {
		return "", fmt.Errorf("check backup vault %s: %w", s.Vault, err)
	}
	// One stable plan per table. Do not silently create overlapping schedules
	// or attach a table to a plan whose rules have changed since a partial setup.
	digest := sha256.Sum256([]byte(table))
	key := fmt.Sprintf("photo-copy-%x", digest[:16])
	schedule := fmt.Sprintf("cron(0 5 %d * ? *)", s.Day)
	plan, err := c.backups.CreateBackupPlan(ctx, &backup.CreateBackupPlanInput{
		CreatorRequestId: aws.String(key),
		BackupPlan: &bt.BackupPlanInput{
			BackupPlanName: aws.String(key),
			Rules: []bt.BackupRuleInput{{
				RuleName:                   aws.String("monthly"),
				ScheduleExpression:         aws.String(schedule),
				ScheduleExpressionTimezone: aws.String("Etc/UTC"),
				TargetBackupVaultName:      aws.String(s.Vault),
				Lifecycle:                  lifecycle,
			}},
		},
	})
	if err != nil {
		return "", fmt.Errorf("check AWS Backup plan %s before retrying: %w", key, err)
	}
	id := plan.BackupPlanId
	if aws.ToString(id) == "" {
		return "", fmt.Errorf("AWS Backup did not return an ID for plan %s", key)
	}
	existing, err := c.backups.GetBackupPlan(ctx, &backup.GetBackupPlanInput{BackupPlanId: id})
	if err != nil {
		return "", fmt.Errorf("plan %s exists; verify its rules before retrying: %w", *id, err)
	}
	if !matchesMonthlyPlan(existing.BackupPlan, schedule, s) {
		return "", fmt.Errorf("plan %s has different rules; review it in AWS Backup", *id)
	}
	assigned, err := c.backups.ListBackupSelections(ctx, &backup.ListBackupSelectionsInput{BackupPlanId: id})
	if err != nil {
		return "", fmt.Errorf("plan %s exists; check resource assignments: %w", *id, err)
	}
	if len(assigned.BackupSelectionsList) > 0 || assigned.NextToken != nil {
		return "", fmt.Errorf("plan %s already has assignments; review them in AWS Backup. No new assignment was requested", *id)
	}
	selection, err := c.backups.CreateBackupSelection(ctx, &backup.CreateBackupSelectionInput{
		BackupPlanId:     id,
		CreatorRequestId: aws.String(key),
		BackupSelection: &bt.BackupSelection{
			SelectionName: aws.String("catalog"),
			IamRoleArn:    aws.String(s.Role),
			Resources:     []string{table},
		},
	})
	if err != nil {
		return "", fmt.Errorf("plan %s exists but table assignment is unconfirmed; check AWS Backup before retrying: %w", *id, err)
	}
	if aws.ToString(selection.SelectionId) == "" {
		return "", fmt.Errorf("check table assignment for plan %s in AWS Backup", *id)
	}
	return *id, nil
}

func matchesMonthlyPlan(plan *bt.BackupPlan, schedule string, s snapshotRequest) bool {
	if plan == nil || len(plan.Rules) != 1 {
		return false
	}
	rule := plan.Rules[0]
	return aws.ToString(rule.TargetBackupVaultName) == s.Vault &&
		aws.ToString(rule.ScheduleExpression) == schedule &&
		aws.ToString(rule.ScheduleExpressionTimezone) == "Etc/UTC" &&
		len(rule.CopyActions) == 0 &&
		rule.Lifecycle != nil &&
		aws.ToInt64(rule.Lifecycle.DeleteAfterDays) == s.Retain &&
		aws.ToInt64(rule.Lifecycle.MoveToColdStorageAfterDays) == s.ColdAfter
}
