package catalog

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func request(h http.Handler, method, path, host, origin, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
	r.Host = host
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.AddCookie(&http.Cookie{Name: "photo-copy-old-session", Value: token})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestHTTPLocalAccessHostOriginAndPreview(t *testing.T) {
	a := openTest(t, nil)
	i := source(t, a)
	host := "127.0.0.1:8787"
	origin := "http://" + host
	h := a.Handler(host)
	for _, tc := range []struct {
		method, path, host, origin, token, body string
		code                                    int
	}{
		{"GET", "/api/items", host, "", "", "", 200},
		{"GET", "/api/media/" + i.ID, host, "", "", "", 200},
		{"GET", "/api/items", "attacker.example", "", "secret", "", 403},
		{"POST", "/api/edit", host, "https://attacker.example", "secret", "{}", 403},
		{"POST", "/api/edit", host, "", "secret", "{}", 403},
		{"POST", "/api/edit", host, origin, "secret", `{"ids":[],"tags":[]}`, 400},
		{"GET", "/api/items", host, "", "secret", "", 200},
		{"GET", "/api/media/" + i.ID, host, "", "secret", "", 200},
		{"GET", "/", host, "", "", "", 200},
		{"GET", "/setup.html", host, "", "", "", 307},
	} {
		t.Run(tc.method+tc.path+tc.host+tc.origin, func(t *testing.T) {
			w := request(h, tc.method, tc.path, tc.host, tc.origin, tc.token, tc.body)
			if w.Code != tc.code {
				t.Fatalf("got %d want %d: %s", w.Code, tc.code, w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
				t.Fatal("missing privacy headers")
			}
		})
	}

}

func TestHTTPLabelSuggestionsAndFiltering(t *testing.T) {
	a := openTest(t, nil)
	i := source(t, a)
	host := "127.0.0.1:8787"
	h := a.Handler(host)
	body := `{"ids":["` + i.ID + `"],"category":"Travel","tags":["Summer","family"]}`
	w := request(h, "POST", "/api/edit", host, "http://"+host, "secret", body)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	w = request(h, "GET", "/api/items?tag=summer&category=Travel&status=pending", host, "", "secret", "")
	var result struct {
		Items   []Item   `json:"items"`
		Tags    []string `json:"tags"`
		Matched int      `json:"matched"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || result.Matched != 1 || len(result.Tags) != 2 {
		t.Fatalf("wrong query result: %+v", result)
	}
	w = request(h, "GET", "/api/items?tag=missing", host, "", "secret", "")
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 0 || result.Matched != 0 {
		t.Fatal("tag filter did not apply")
	}
}

func TestHTTPForgetTagsAfterLastUseAcrossSources(t *testing.T) {
	a := openTest(t, nil)
	host := "127.0.0.1:8787"
	h := a.Handler(host)
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	if err := a.store.PutMany([]Item{
		{Asset: Asset{ID: first, Tags: []string{"family", "summer"}}, Paths: []string{"sources/home/photo.png"}},
		{Asset: Asset{ID: second, Tags: []string{"family"}}, Paths: []string{"sources/work/photo.png"}},
	}); err != nil {
		t.Fatal(err)
	}
	clearAndCheck := func(id string, want []string) {
		t.Helper()
		body := `{"ids":["` + id + `"],"tags":[]}`
		w := request(h, "POST", "/api/edit", host, "http://"+host, "", body)
		if w.Code != http.StatusOK {
			t.Fatal(w.Body.String())
		}
		w = request(h, "GET", "/api/items?source=home", host, "", "", "")
		var result struct {
			Tags []string `json:"tags"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Tags == nil || !slices.Equal(result.Tags, want) {
			t.Fatalf("got suggestions %v, want %v", result.Tags, want)
		}
	}
	clearAndCheck(first, []string{"family"})
	clearAndCheck(second, []string{})
}

func TestHTTPBatchMigrationAndRangePreview(t *testing.T) {
	c := newFake()
	a := openTest(t, c)
	i := source(t, a)
	host := "127.0.0.1:8787"
	h := a.Handler(host)
	w := request(h, "POST", "/api/migrate", host, "http://"+host, "secret", `{"ids":["`+i.ID+`"]}`)
	if w.Code != 202 {
		t.Fatal(w.Body.String())
	}
	waitJob(t, a)
	if !onlyItem(t, a).Migrated || len(c.records) != 1 {
		t.Fatal("HTTP migration did not reach cloud")
	}
	r := httptest.NewRequest("GET", "http://"+host+"/api/media/"+i.ID, nil)
	r.AddCookie(&http.Cookie{Name: "photo-copy-old-session", Value: "secret"})
	r.Header.Set("Range", "bytes=0-3")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 206 || w.Body.String() != "synt" {
		t.Fatalf("range preview: %d %q", w.Code, w.Body.String())
	}
}

func TestLocalPageReloadAndMutationAfterHandlerRestart(t *testing.T) {
	app := openTest(t, nil)
	const host = "127.0.0.1:8787"
	item := source(t, app)
	for _, handler := range []http.Handler{app.Handler(host), app.Handler(host)} {
		for _, staleCookie := range []string{"", "expired-launch-token"} {
			for _, path := range []string{"/", "/api/status", "/api/items"} {
				w := request(handler, "GET", path, host, "", staleCookie, "")
				if w.Code != http.StatusOK {
					t.Fatalf("reload %s: %d %s", path, w.Code, w.Body.String())
				}
				if len(w.Result().Cookies()) != 0 {
					t.Fatal("local access must not require a session cookie")
				}
			}
			w := request(handler, "POST", "/api/edit", host, "http://"+host, staleCookie, `{"ids":["`+item.ID+`"],"tags":["local"]}`)
			if w.Code != http.StatusOK {
				t.Fatalf("local action: %d %s", w.Code, w.Body.String())
			}
		}
		r := httptest.NewRequest("GET", "http://"+host+"/api/items", nil)
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("cross-site read allowed: %d", w.Code)
		}
	}
}

func TestMediaDetailsEditSearchAndSync(t *testing.T) {
	cloud := newFake()
	a := openTest(t, cloud)
	i := source(t, a)
	if i.Title != "photo.png" || i.Description != "" {
		t.Fatalf("initial details: %+v", i)
	}
	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	save := func(fields string) {
		t.Helper()
		w := request(h, "POST", "/api/edit", host, "http://"+host, "", `{"ids":["`+i.ID+`"],`+fields+`}`)
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	save(`"title":"Sunset","description":"Last night\non the coast","date":"2001-02-03T04:05:06Z"`)
	save(`"category":"Travel","tags":["family"]`)
	for _, q := range []string{"sunset", "COAST", "photo.png"} {
		w := request(h, "GET", "/api/items?q="+q, host, "", "", "")
		var result struct {
			Items []Item `json:"items"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Items) != 1 || result.Items[0].Title != "Sunset" || result.Items[0].Description != "Last night\non the coast" {
			t.Fatalf("search %q: %s", q, w.Body.String())
		}
	}
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	b := openTest(t, cloud)
	if err := b.Refresh(); err != nil {
		t.Fatal(err)
	}
	waitJob(t, b)
	got := onlyItem(t, b)
	if got.Name != i.Name || got.Title != "Sunset" || got.Description != "Last night\non the coast" || got.Category != "Travel" || got.Date.Format(time.RFC3339) != "2001-02-03T04:05:06Z" {
		t.Fatalf("cloud copy: %+v", got)
	}
	save(`"title":"  ","description":""`)
	got = onlyItem(t, a)
	if got.Title != i.Name || got.Description != "" || !got.Dirty || !got.Edited {
		t.Fatalf("cleared details: %+v", got)
	}
}

func TestBulkEditPreservesMediaDetails(t *testing.T) {
	a := openTest(t, nil)
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	if err := a.store.PutMany([]Item{
		{Asset: Asset{ID: first, Name: "one.png", Title: "One", Description: "First"}},
		{Asset: Asset{ID: second, Name: "two.mov"}},
	}); err != nil {
		t.Fatal(err)
	}
	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	ids := `{"ids":["` + first + `","` + second + `"],`
	w := request(h, "POST", "/api/edit", host, "http://"+host, "", ids+`"title":"shared"}`)
	if w.Code != http.StatusConflict {
		t.Fatal(w.Code)
	}
	w = request(h, "POST", "/api/edit", host, "http://"+host, "", ids+`"category":"Trip"}`)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	for id, title := range map[string]string{first: "One", second: "two.mov"} {
		got, err := a.store.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Title != title || got.Category != "Trip" || (id == first && got.Description != "First") {
			t.Fatalf("bulk edit: %+v", got)
		}
	}
}
