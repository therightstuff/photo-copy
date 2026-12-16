package catalog

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRestartRequiresSameOriginAndConfirmation(t *testing.T) {
	const host = "127.0.0.1:8787"
	calls := 0
	handler := RestartHandler(host, http.NotFoundHandler(), func() bool { calls++; return calls == 1 })
	for _, tc := range []struct {
		host, origin, body string
		status             int
	}{
		{"attacker.test", "http://" + host, `{"confirmed":true}`, 403},
		{host, "http://attacker.test", `{"confirmed":true}`, 403},
		{host, "", `{"confirmed":true}`, 403},
		{host, "http://" + host, `{"confirmed":false}`, 400},
		{host, "http://" + host, `{"confirmed":true}`, 202},
		{host, "http://" + host, `{"confirmed":true}`, 409},
	} {
		w := request(handler, "POST", "/api/restart", tc.host, tc.origin, "", tc.body)
		if w.Code != tc.status {
			t.Fatalf("got %d: %s; want %d", w.Code, w.Body.String(), tc.status)
		}
	}
	if calls != 2 {
		t.Fatalf("restart called %d times", calls)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "http://"+host+"/api/restart", nil)
	handler.ServeHTTP(w, r)
	if w.Code == 202 {
		t.Fatal("GET restarted app")
	}
}
