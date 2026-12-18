package catalog

import (
	"context"
	"fmt"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type backupStatus struct {
	Enabled bool  `json:"enabled"`
	Days    int32 `json:"days,omitempty"`
}

type backupCatalog interface {
	backupStatus(context.Context) (backupStatus, error)
	enableBackups(context.Context, int32) error
}

func (c *AWSCloud) backupStatus(ctx context.Context) (backupStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	out, err := c.ddb.DescribeContinuousBackups(ctx, &dynamodb.DescribeContinuousBackupsInput{TableName: aws.String(c.table)})
	if err != nil {
		return backupStatus{}, fmt.Errorf("check point-in-time recovery for %s (requires dynamodb:DescribeContinuousBackups): %w", c.table, err)
	}
	// ContinuousBackupsStatus can be ENABLED even when user-restorable PITR is off.
	if d := out.ContinuousBackupsDescription; d != nil && d.PointInTimeRecoveryDescription != nil {
		p := d.PointInTimeRecoveryDescription
		switch p.PointInTimeRecoveryStatus {
		case dt.PointInTimeRecoveryStatusEnabled:
			return backupStatus{Enabled: true, Days: aws.ToInt32(p.RecoveryPeriodInDays)}, nil
		case dt.PointInTimeRecoveryStatusDisabled:
			return backupStatus{}, nil
		}
	}
	return backupStatus{}, fmt.Errorf("AWS did not report point-in-time recovery status for %s; check again before changing backups", c.table)
}

func (c *AWSCloud) enableBackups(ctx context.Context, days int32) error {
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	_, err := c.ddb.UpdateContinuousBackups(ctx, &dynamodb.UpdateContinuousBackupsInput{
		TableName: aws.String(c.table),
		PointInTimeRecoverySpecification: &dt.PointInTimeRecoverySpecification{
			PointInTimeRecoveryEnabled: aws.Bool(true), RecoveryPeriodInDays: aws.Int32(days),
		},
	})
	if err != nil {
		return fmt.Errorf("could not confirm backup activation for %s (requires dynamodb:UpdateContinuousBackups); check status before retrying: %w", c.table, err)
	}
	return nil
}

// Recheck immediately before enabling so an existing recovery window is preserved.
func ensureBackups(ctx context.Context, cloud Cloud, days int32) (backupStatus, error) {
	if days < 1 || days > 35 {
		return backupStatus{}, fmt.Errorf("recovery window must be 1–35 days")
	}
	c, ok := cloud.(backupCatalog)
	if !ok {
		return backupStatus{}, fmt.Errorf("backup configuration is unavailable")
	}
	status, err := c.backupStatus(ctx)
	if err != nil || status.Enabled {
		return status, err
	}
	if err = c.enableBackups(ctx, days); err != nil {
		return backupStatus{}, err
	}
	status, err = c.backupStatus(ctx)
	if err != nil {
		return backupStatus{}, fmt.Errorf("backup request accepted but verification failed: %w", err)
	}
	if !status.Enabled {
		return backupStatus{}, fmt.Errorf("AWS has not confirmed point-in-time recovery yet; check backup status again shortly")
	}
	return status, nil
}

// A connected workspace uses the active client. Never accept a different table
// or require the user to reconfigure their bucket to enable backups.
func (a *App) connectedBackups(w http.ResponseWriter, r *http.Request) {
	if a.storage == nil {
		http.Error(w, "Storage setup is unavailable", http.StatusServiceUnavailable)
		return
	}
	if !a.gate.TryLock() {
		http.Error(w, "Another operation is running", http.StatusConflict)
		return
	}
	defer a.gate.Unlock()
	opts, cloud := a.storageSnapshot()
	c, ok := cloud.(backupCatalog)
	if !ok || opts.Table == "" {
		http.Error(w, "Connect a DynamoDB table first", http.StatusBadRequest)
		return
	}
	var status backupStatus
	var err error
	if r.Method == http.MethodPost {
		var body struct {
			Table     string `json:"table"`
			Region    string `json:"region"`
			Confirmed bool   `json:"confirmed"`
			Days      int32  `json:"days"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !body.Confirmed || body.Table != opts.Table || body.Region != opts.Region || body.Days < 1 || body.Days > 35 {
			http.Error(w, "Confirm the connected table and a recovery window of 1–35 days", http.StatusBadRequest)
			return
		}
		if err = cloud.ValidateCatalog(r.Context()); err == nil {
			status, err = ensureBackups(r.Context(), cloud, body.Days)
		}
	} else {
		status, err = c.backupStatus(r.Context())
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]any{"table": opts.Table, "region": opts.Region, "backups": status})
}
