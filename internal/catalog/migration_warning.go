package catalog

import (
	"context"
	"errors"
	"net"
	"strings"
	"syscall"

	"github.com/aws/smithy-go"
	"github.com/briandeitte/photo-copy/internal/logging"
)

type migrationWarning struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// Classify shared failures only. For example, a single forbidden S3 key
// doesn't establish that the session has expired.
func migrationBlocker(err error) string {
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "ExpiredToken", "ExpiredTokenException", "InvalidClientTokenId", "InvalidAccessKeyId", "InvalidToken", "UnrecognizedClientException", "RequestExpired":
			return "credentials"
		case "ServiceUnavailable", "RequestTimeout", "RequestTimeoutException", "InternalServerError", "SlowDown":
			return "connection"
		}
	}
	// Some credential provider failures are wrapped by internal SDK types.
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "aws sso login") || strings.Contains(message, "sso session has expired") {
		return "sso"
	}
	var network *net.OpError
	var dns *net.DNSError
	var timeout net.Error
	var send interface{ ConnectionError() bool }
	var response interface{ HTTPStatusCode() int }
	if errors.As(err, &network) || errors.As(err, &dns) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		(errors.As(err, &timeout) && timeout.Timeout()) ||
		(errors.As(err, &send) && send.ConnectionError()) ||
		(errors.As(err, &response) && response.HTTPStatusCode() >= 500) {
		return "connection"
	}
	if strings.Contains(message, "get credentials:") || strings.Contains(message, "expired credentials") || strings.Contains(message, "failed to refresh cached credentials") {
		return "credentials"
	}
	return ""
}

// Re-enter the claim loop without checkpointing or advancing the queue.
// A pending manual interruption takes precedence over a new prompt.
func (a *App) pauseForCloud(ctx context.Context, err error, batch *logging.Batch) bool {
	if ctx.Err() != nil {
		return false
	}
	reason := migrationBlocker(err)
	if reason == "" {
		return false
	}
	answer := make(chan string, 1)
	a.jobMu.Lock()
	if a.job.Request != "" {
		a.jobMu.Unlock()
		return true
	}
	a.job.MigrationWarning = &migrationWarning{ID: revision(), Reason: reason}
	a.migrationAnswer = answer
	a.job.Warnings++
	batch.Warnings++
	a.job.BatchCounts = batch.Counts()
	a.jobMu.Unlock()
	a.activityLogger().Warn("[catalog] Migration paused (%s). Check AWS access and choose Retry and continue or Stop in the browser.", reason)
	if a.onMigrationWarning != nil {
		a.onMigrationWarning()
	}
	select {
	case <-ctx.Done():
	case action := <-answer:
		// The SDK can cache a failed SSO refresh even after a fresh login.
		if action == "retry" && reason != "connection" {
			if c, ok := a.cloudClient().(*AWSCloud); ok && c.credentials != nil {
				c.credentials.Invalidate()
			}
		}
	}
	return true
}
