package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestDisconnectProtectsOpenWorkspace(t *testing.T) {
	a := openTest(t, nil)
	const host = "127.0.0.1:8787"
	const origin = "http://" + host
	calls := 0
	handler := a.DisconnectHandler(host, a.Handler(host), func() error {
		calls++
		return errors.New("cannot save settings")
	}, func(error) { t.Fatal("unexpected close") })
	path, err := json.Marshal(a.opts.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"confirmed":true,"workspace":` + string(path) + `}`
	check := func(from, payload string, want int) {
		t.Helper()
		w := request(handler, "POST", "/api/disconnect", host, from, "", payload)
		if w.Code != want {
			t.Fatalf("disconnect returned %d: %s", w.Code, w.Body.String())
		}
	}
	check("http://other.test", body, 403)
	check(origin, `{"workspace":`+string(path)+`}`, 400)
	check(origin, `{"confirmed":true,"workspace":"another"}`, 400)
	done := make(chan struct{})
	if err := a.start("Migrate selection", func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			return nil
		}
	}); err != nil {
		t.Fatal(err)
	}
	check(origin, body, 409)
	close(done)
	a.wg.Wait()
	if calls != 0 {
		t.Fatal("changed startup settings before confirmation or while busy")
	}
	check(origin, body, 409)
	if calls != 1 || request(handler, "GET", "/api/status", host, "", "", "").Code != 200 {
		t.Fatal("failed save should leave the workspace usable")
	}
}
