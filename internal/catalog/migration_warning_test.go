package catalog

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aws/smithy-go"
)

type interruptedCloud struct {
	*fakeCloud
	attempts []string
	failure  error
}

func (c *interruptedCloud) Ensure(ctx context.Context, asset Asset, f *os.File) error {
	c.attempts = append(c.attempts, asset.ID)
	if len(c.attempts) > 1 && c.failure != nil {
		return c.failure
	}
	return c.fakeCloud.Ensure(ctx, asset, f)
}

func TestHTTPMigrationWarning(t *testing.T) {
	for _, tc := range []struct {
		name, reason, action string
		failure              error
	}{
		{"SSO", "sso", "retry", errors.New("operation error S3: HeadObject, get identity: get credentials: the SSO session has expired or is invalid, run `aws sso login`: the SSO session has expired or is invalid")},
		{"reset", "connection", "retry", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}},
		{"network", "connection", "stop", fmt.Errorf("HeadObject: %w", &net.DNSError{Err: "network unavailable"})},
		{"timeout", "connection", "cancel", context.DeadlineExceeded},
		{"metadata", "credentials", "retry", &smithy.GenericAPIError{Code: "ExpiredTokenException", Message: "private provider output"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &interruptedCloud{fakeCloud: newFake(), failure: tc.failure}
			a := openTest(t, c)
			var ids []string
			for _, name := range []string{"first.png", "second.png", "third.png"} {
				if err := os.WriteFile(filepath.Join(a.root.Name(), name), []byte(name), 0600); err != nil {
					t.Fatal(err)
				}
				item, err := a.catalogFile(t.Context(), a.root, name)
				if err != nil {
					t.Fatal(err)
				}
				item.Paths = []string{name}
				if err := a.store.Put(item); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, item.ID)
			}
			if tc.name == "metadata" {
				c.failure = nil
				c.saveErr = tc.failure
			}
			ready := make(chan struct{}, 2)
			a.onMigrationWarning = func() { ready <- struct{}{} }
			submitMigration(t, a, ids, "", 202)
			finished := make(chan struct{})
			go func() { a.wg.Wait(); close(finished) }()
			prompt := func() Job {
				t.Helper()
				select {
				case <-ready:
				case <-finished:
					t.Fatalf("job ended before warning: %+v", a.jobState())
				}
				var status struct{ Job Job }
				catalogRequest(t, a, "status", nil, 200, &status)
				j := status.Job
				if !j.Running || j.MigrationWarning == nil || j.MigrationWarning.Reason != tc.reason || !slices.Equal(j.MigratingIDs, ids[j.Done:]) || j.MigratingID != ids[j.Done] {
					t.Fatalf("unexpected pause: %+v", j)
				}
				item, err := a.store.Get(j.MigratingID)
				if err != nil || item.Error != "" || item.Migrated {
					t.Fatalf("checkpointed blocked item: %+v %v", item, err)
				}
				return j
			}
			j := prompt()
			done := 1
			if tc.name == "metadata" {
				done = 0
			}
			if j.Done != done || !slices.Equal(c.attempts, ids[:done+1]) {
				t.Fatalf("advanced queue: %+v %v", j, c.attempts)
			}
			control := map[string]string{"job": j.ID, "warning": j.MigrationWarning.ID, "action": tc.action}
			switch tc.action {
			case "retry":
				catalogRequest(t, a, "migrations/control", control, 202, nil)
				next := prompt()
				if next.Done != done || next.MigratingID != j.MigratingID {
					t.Fatal("lost position")
				}
				catalogRequest(t, a, "migrations/control", control, 409, nil)
				control["warning"] = next.MigrationWarning.ID
				c.failure = nil
				c.saveErr = nil
			case "cancel":
				a.cancel()
				waitJob(t, a)
				pending := pendingBatches(t, a)
				if !a.jobState().Cancelled || len(pending) != 1 || pending[0].Count != 2 {
					t.Fatal("lost interrupted queue")
				}
				return
			}
			catalogRequest(t, a, "migrations/control", control, 202, nil)
			waitJob(t, a)
			final := a.jobState()
			if final.Error != "" || final.MigrationWarning != nil || len(pendingBatches(t, a)) != 0 {
				t.Fatalf("unexpected outcome: %+v", final)
			}
			if tc.action == "stop" {
				if final.Interruption != "stop" || final.Done != 1 || len(c.records) != 1 || len(c.attempts) != 2 {
					t.Fatalf("bad stop: %+v", final)
				}
				return
			}
			want := append(slices.Clone(ids[:done+1]), ids[done])
			want = append(want, ids[done:]...)
			if !slices.Equal(c.attempts, want) || len(c.records) != 3 || !strings.Contains(final.BatchCounts, "successes=3 failures=0") {
				t.Fatalf("retry: %v %+v", c.attempts, final)
			}
		})
	}
}
