package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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
	Review    bool   `json:"review"`
	Revision  string `json:"revision"`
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
var catalogSelection = regexp.MustCompile(`^catalog(-[a-f0-9]{16})?$`)
var vaultName = regexp.MustCompile(`^[a-zA-Z0-9_-]{2,50}$`)

func (s snapshotRequest) validate(o Options) error {
	if s.Review && s.Kind != "monthly" || s.Review == s.Confirmed || s.Table != o.Table || s.Region != o.Region {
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
		target := aws.ToString(table.TableArn)
		review, inspectErr := c.reviewMonthly(ctx, target, req)
		if inspectErr != nil {
			http.Error(w, inspectErr.Error(), http.StatusBadGateway)
			return
		}
		if req.Review {
			writeJSON(w, review)
			return
		}
		if review.Revision != req.Revision {
			http.Error(w, "Schedule or proposal changed. Review the schedule again.", http.StatusConflict)
			return
		}
		identifier, err = c.applyMonthly(ctx, target, req, review)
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

type monthlyReview struct {
	ID        string           `json:"id"`
	Current   *snapshotRequest `json:"current"`
	Revision  string           `json:"revision"`
	key       string
	selection string
	plan      *bt.BackupPlan
}

func (c *AWSCloud) reviewMonthly(ctx context.Context, table string, s snapshotRequest) (*monthlyReview, error) {
	target, err := arn.Parse(table)
	if err != nil || target.Service != "dynamodb" || target.Region != s.Region || target.Resource != "table/"+s.Table || target.AccountID == "" {
		return nil, fmt.Errorf("could not verify the connected table ARN")
	}
	role, err := arn.Parse(s.Role)
	if err != nil || target.AccountID != role.AccountID || target.Partition != role.Partition {
		return nil, fmt.Errorf("the backup role must belong to the table account")
	}

	digest := sha256.Sum256([]byte(table))
	m := &monthlyReview{key: fmt.Sprintf("photo-copy-%x", digest[:16])}
	pages := backup.NewListBackupPlansPaginator(c.backups, &backup.ListBackupPlansInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list AWS Backup plans: %w", err)
		}
		for _, item := range page.BackupPlansList {
			if aws.ToString(item.BackupPlanName) != m.key && aws.ToString(item.CreatorRequestId) != m.key {
				continue
			}
			if m.ID != "" || aws.ToString(item.BackupPlanId) == "" {
				return nil, fmt.Errorf("cannot identify a unique monthly plan; check AWS Backup")
			}
			m.ID = *item.BackupPlanId
		}
	}
	var version string
	if m.ID != "" {
		version, err = c.readMonthly(ctx, table, m)
		if err != nil {
			return nil, err
		}
	}
	// Bind confirmation to both the proposed values and the AWS state reviewed.
	s.Review, s.Confirmed, s.Revision = false, false, ""
	data, err := json.Marshal([]any{table, s, m.ID, version, m.selection, m.Current})
	if err != nil {
		return nil, err
	}
	m.Revision = fmt.Sprintf("%x", sha256.Sum256(data))
	return m, nil
}

func (c *AWSCloud) readMonthly(ctx context.Context, table string, m *monthlyReview) (string, error) {
	id := aws.String(m.ID)
	existing, err := c.backups.GetBackupPlan(ctx, &backup.GetBackupPlanInput{BackupPlanId: id})
	if err != nil {
		return "", fmt.Errorf("read backup plan %s: %w", m.ID, err)
	}
	m.plan = existing.BackupPlan
	unsupported := fmt.Errorf("plan %s has custom rules or assignments; review it in AWS Backup", m.ID)
	if aws.ToString(existing.CreatorRequestId) != m.key || m.plan == nil || aws.ToString(m.plan.BackupPlanName) != m.key || len(m.plan.Rules) != 1 {
		return "", unsupported
	}
	r := m.plan.Rules[0]
	if aws.ToString(r.RuleName) != "monthly" || r.Lifecycle == nil || r.Lifecycle.DeleteAfterDays == nil || r.Lifecycle.DeleteAfterEvent != "" || len(r.CopyActions) > 0 || aws.ToBool(r.EnableContinuousBackup) || aws.ToString(r.ScheduleExpressionTimezone) != "Etc/UTC" {
		return "", unsupported
	}
	current := &snapshotRequest{Vault: aws.ToString(r.TargetBackupVaultName), Retain: aws.ToInt64(r.Lifecycle.DeleteAfterDays), ColdAfter: aws.ToInt64(r.Lifecycle.MoveToColdStorageAfterDays)}
	expression := aws.ToString(r.ScheduleExpression)
	if _, err := fmt.Sscanf(expression, "cron(0 5 %d * ? *)", &current.Day); err != nil || expression != current.schedule() {
		return "", unsupported
	}
	m.Current = current
	list, err := c.backups.ListBackupSelections(ctx, &backup.ListBackupSelectionsInput{BackupPlanId: id})
	if err != nil {
		return "", fmt.Errorf("check assignments for plan %s: %w", m.ID, err)
	}
	if len(list.BackupSelectionsList) > 1 || aws.ToString(list.NextToken) != "" {
		return "", unsupported
	}
	if len(list.BackupSelectionsList) == 1 {
		m.selection = aws.ToString(list.BackupSelectionsList[0].SelectionId)
		if m.selection == "" {
			return "", unsupported
		}
		out, err := c.backups.GetBackupSelection(ctx, &backup.GetBackupSelectionInput{BackupPlanId: id, SelectionId: aws.String(m.selection)})
		if err != nil {
			return "", fmt.Errorf("read assignment for plan %s: %w", m.ID, err)
		}
		a := out.BackupSelection
		if a == nil || !catalogSelection.MatchString(aws.ToString(a.SelectionName)) || len(a.Resources) != 1 || a.Resources[0] != table || len(a.NotResources)+len(a.ListOfTags) > 0 || aws.ToString(a.IamRoleArn) == "" {
			return "", unsupported
		}
		if cond := a.Conditions; cond != nil && len(cond.StringEquals)+len(cond.StringLike)+len(cond.StringNotEquals)+len(cond.StringNotLike) > 0 {
			return "", unsupported
		}
		current.Role = *a.IamRoleArn
	}
	return aws.ToString(existing.VersionId), nil
}

func (s snapshotRequest) schedule() string { return fmt.Sprintf("cron(0 5 %d * ? *)", s.Day) }
func (s snapshotRequest) sameRule(other *snapshotRequest) bool {
	return other != nil && s.Day == other.Day && s.Retain == other.Retain && s.ColdAfter == other.ColdAfter && s.Vault == other.Vault
}

func (m *monthlyReview) input(s snapshotRequest) *bt.BackupPlanInput {
	rule := bt.BackupRuleInput{RuleName: aws.String("monthly"), ScheduleExpression: aws.String(s.schedule()), ScheduleExpressionTimezone: aws.String("Etc/UTC"), TargetBackupVaultName: aws.String(s.Vault), Lifecycle: &bt.Lifecycle{DeleteAfterDays: aws.Int64(s.Retain)}}
	if s.ColdAfter > 0 {
		rule.Lifecycle.MoveToColdStorageAfterDays = aws.Int64(s.ColdAfter)
	}
	plan := &bt.BackupPlanInput{BackupPlanName: aws.String(m.key)}
	if m.plan != nil {
		previous := m.plan.Rules[0]
		rule.StartWindowMinutes = previous.StartWindowMinutes
		rule.CompletionWindowMinutes = previous.CompletionWindowMinutes
		rule.RecoveryPointTags = previous.RecoveryPointTags
		rule.IndexActions = previous.IndexActions
		rule.ScanActions = previous.ScanActions
		rule.LocalBackupConfiguration = previous.LocalBackupConfiguration
		rule.TargetLogicallyAirGappedBackupVaultArn = previous.TargetLogicallyAirGappedBackupVaultArn
		rule.Lifecycle.OptInToArchiveForSupportedResources = previous.Lifecycle.OptInToArchiveForSupportedResources
		plan.AdvancedBackupSettings = m.plan.AdvancedBackupSettings
		plan.ScanSettings = m.plan.ScanSettings
	}
	plan.Rules = []bt.BackupRuleInput{rule}
	return plan
}

func (c *AWSCloud) applyMonthly(ctx context.Context, table string, s snapshotRequest, m *monthlyReview) (string, error) {
	if s.sameRule(m.Current) && m.Current.Role == s.Role {
		return m.ID, nil
	}
	region, err := c.backups.DescribeRegionSettings(ctx, &backup.DescribeRegionSettingsInput{})
	if err != nil {
		return "", fmt.Errorf("check AWS Backup settings: %w", err)
	}
	if !region.ResourceTypeOptInPreference["DynamoDB"] {
		return "", fmt.Errorf("enable DynamoDB in AWS Backup settings for %s first", s.Region)
	}

	if s.ColdAfter > 0 && !region.ResourceTypeManagementPreference["DynamoDB"] {
		return "", fmt.Errorf("cold storage requires advanced DynamoDB backup features in %s", s.Region)
	}
	if _, err = c.backups.DescribeBackupVault(ctx, &backup.DescribeBackupVaultInput{BackupVaultName: aws.String(s.Vault)}); err != nil {
		return "", fmt.Errorf("check backup vault %s: %w", s.Vault, err)
	}

	if m.ID == "" {
		plan, err := c.backups.CreateBackupPlan(ctx, &backup.CreateBackupPlanInput{CreatorRequestId: aws.String(m.key), BackupPlan: m.input(s)})
		if err != nil {
			return "", fmt.Errorf("check AWS Backup plan %s before retrying: %w", m.key, err)
		}
		m.ID = aws.ToString(plan.BackupPlanId)
		if m.ID == "" {
			return "", fmt.Errorf("AWS Backup did not return an ID for plan %s", m.key)
		}
		if _, err = c.readMonthly(ctx, table, m); err != nil {
			return "", err
		}
		if !s.sameRule(m.Current) || m.selection != "" {
			return "", fmt.Errorf("plan %s already exists with different settings or assignments; review again", m.ID)
		}
	} else if !s.sameRule(m.Current) {
		if _, err = c.backups.UpdateBackupPlan(ctx, &backup.UpdateBackupPlanInput{BackupPlanId: aws.String(m.ID), BackupPlan: m.input(s)}); err != nil {
			return "", fmt.Errorf("check AWS Backup plan %s before retrying update: %w", m.ID, err)
		}
	}
	if m.Current.Role == s.Role {
		return m.ID, nil
	}
	// Add the replacement first so a rejected role never removes coverage.
	name, key := "catalog", m.key
	if m.selection != "" {
		name = "catalog-" + m.Revision[:16]
		key = name
	}
	id := aws.String(m.ID)
	selection, err := c.backups.CreateBackupSelection(ctx, &backup.CreateBackupSelectionInput{
		BackupPlanId:     id,
		CreatorRequestId: aws.String(key),
		BackupSelection: &bt.BackupSelection{
			SelectionName: aws.String(name),
			IamRoleArn:    aws.String(s.Role),
			Resources:     []string{table},
		},
	})
	if err != nil {
		return "", fmt.Errorf("plan %s exists but table assignment is unconfirmed; check AWS Backup before retrying: %w", *id, err)
	}
	if aws.ToString(selection.SelectionId) == "" || *selection.SelectionId == m.selection {
		return "", fmt.Errorf("check table assignment for plan %s in AWS Backup", *id)
	}

	if m.selection != "" {
		if _, err = c.backups.DeleteBackupSelection(ctx, &backup.DeleteBackupSelectionInput{BackupPlanId: id, SelectionId: aws.String(m.selection)}); err != nil {
			return "", fmt.Errorf("new role assigned but removal of the old assignment is unconfirmed; check plan %s in AWS Backup: %w", m.ID, err)
		}
	}
	return m.ID, nil
}
