package catalog

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestHTTPRestoreSelection(t *testing.T) {
	a := openTest(t, nil)
	item := readySource(t, a)
	host := "127.0.0.1:8787"
	h := a.Handler(host)
	lookup := func(trashed bool, ids ...string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]any{"ids": ids, "trashed": trashed})
		if err != nil {
			t.Fatal(err)
		}
		return request(h, "POST", "/api/selection", host, "http://"+host, "", string(body))
	}
	if w := lookup(false, item.ID, item.ID); w.Code != http.StatusBadRequest {
		t.Fatalf("repeated IDs returned %d", w.Code)
	}
	check := func(trashed bool, count int) {
		t.Helper()
		w := lookup(trashed, strings.Repeat("0", 64), item.ID)
		var got []Item
		if w.Code != http.StatusOK {
			t.Fatal(w.Body.String())
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != count || (count == 1 && (got[0].ID != item.ID || got[0].Trashed != trashed || !trashed && !got[0].Ready)) {
			t.Fatalf("unexpected restored items: %s", w.Body.String())
		}
	}
	check(false, 1)
	if err := a.review([]string{item.ID}, "trash"); err != nil {
		t.Fatal(err)
	}
	check(false, 0)
	check(true, 1)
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
	i := readySource(t, a)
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

func TestBulkTagMergeValidatesEveryItemBeforeSaving(t *testing.T) {
	a := openTest(t, nil)
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	tags := make([]string, 50)
	for n := range tags {
		tags[n] = fmt.Sprintf("tag%02d", n)
	}
	if err := a.store.PutMany([]Item{
		{Asset: Asset{ID: first, Category: "Home", Tags: []string{"tag00", "unique"}}},
		{Asset: Asset{ID: second, Category: "Travel", Tags: tags}},
	}); err != nil {
		t.Fatal(err)
	}
	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	post := func(remove string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"ids":[%q,%q],"tags":["tag00","new"],"bulk":{"keepCategory":true,"removeTags":[%q]}}`, first, second, remove)
		return request(h, "POST", "/api/edit", host, "http://"+host, "", body)
	}
	if w := post("unique"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "50 tags") {
		t.Fatalf("over limit: %d %s", w.Code, w.Body)
	}
	check := func(id, category string, want []string) {
		t.Helper()
		got, err := a.store.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Category != category || !slices.Equal(got.Tags, want) {
			t.Fatalf("got category %q tags %v, want %q %v", got.Category, got.Tags, category, want)
		}
	}
	check(first, "Home", []string{"tag00", "unique"})
	check(second, "Travel", tags)
	if w := post("tag49"); w.Code != http.StatusOK {
		t.Fatalf("at limit: %d %s", w.Code, w.Body)
	}
	check(first, "Home", []string{"new", "tag00", "unique"})
	check(second, "Travel", append([]string{"new"}, tags[:49]...))
	undo := a.changes.options()["undo"]
	if err := a.replay("undo", undo.ID); err != nil {
		t.Fatal(err)
	}
	check(first, "Home", []string{"tag00", "unique"})
	check(second, "Travel", tags)
}

func TestHTTPImportedMediaTimestampSort(t *testing.T) {
	a := openTest(t, nil)
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "takeout.zip"))
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	archiveDate := time.Date(2010, 1, 2, 0, 0, 0, 0, time.UTC)
	for name, data := range map[string]string{
		"plain.png":       "no sidecar",
		"broken.png":      "bad sidecar",
		"broken.png.json": "{",
		"dated.png":       "has capture time",
		"dated.png.json":  `{"photoTakenTime":{"timestamp":"1640000000"}}`,
	} {
		w, err := z.CreateHeader(&zip.FileHeader{Name: "Google Photos/Trip/" + name, Modified: archiveDate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.ImportTakeout(dir); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	got := listSortedItems(t, a, "")
	if len(got) != 3 || got[0].Name != "dated.png" || !got[0].Date.Equal(time.Unix(1640000000, 0)) {
		t.Fatalf("expected capture time first, got %+v", got)
	}
	for _, item := range got[1:] {
		if !item.Date.Equal(archiveDate) {
			t.Errorf("%s date = %s, want ZIP date %s", item.Name, item.Date, archiveDate)
		}
	}
}

func listSortedItems(t *testing.T, a *App, query string) []Item {
	t.Helper()
	const host = "127.0.0.1:8787"
	w := request(a.Handler(host), "GET", "/api/items"+query, host, "", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d: %s", w.Code, w.Body)
	}
	var result struct{ Items []Item }
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result.Items
}

func TestHTTPMediaSortByFieldAndPriority(t *testing.T) {
	a := openTest(t, nil)
	items := []Item{
		{Asset: Asset{ID: strings.Repeat("a", 64), Name: "a.mkv", Title: "C", Category: "B", Size: 100, Date: time.Unix(1, 0)}, Migrated: true},
		{Asset: Asset{ID: strings.Repeat("b", 64), Name: "b.heic", Title: "A", Category: "A", Size: 30, Date: time.Unix(3, 0)}},
		{Asset: Asset{ID: strings.Repeat("c", 64), Name: "c.png", Title: "B", Category: "A", Size: 2, Date: time.Unix(2, 0)}},
	}
	if err := a.store.PutMany(items); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ query, want string }{
		{"", "bca"},
		{"?sort=timestamp:asc", "acb"},
		{"?sort=title:asc", "bca"},
		{"?sort=title:desc", "acb"},
		{"?sort=size:asc", "cba"},
		{"?sort=mediaType:asc", "bca"},
		{"?sort=mediaType:desc", "abc"},
		{"?sort=mediaType:asc&sort=size:asc", "cba"},
		{"?sort=migration:asc", "bca"},
		{"?sort=migration:desc", "abc"},
		{"?sort=category:asc&sort=title:desc", "cba"},
		{"?sort=timestamp:desc&sort=title:desc", "bca"},
		{"?sort=title:desc&offset=1", "cb"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			var got strings.Builder
			for _, item := range listSortedItems(t, a, tc.query) {
				got.WriteString(item.ID[:1])
			}
			if got.String() != tc.want {
				t.Fatalf("order = %s, want %s", got.String(), tc.want)
			}
		})
	}
}

func TestHTTPRotateMedia(t *testing.T) {
	a := openTest(t, newFake())
	item := source(t, a)
	host := "127.0.0.1:8787"
	h := a.Handler(host)
	for _, step := range []struct {
		action string
		want   int
	}{
		{"rotate-left", 270}, {"rotate-right", 0}, {"rotate-right", 90},
	} {
		body := `{"id":"` + item.ID + `","action":"` + step.action + `"}`
		w := request(h, "POST", "/api/review", host, "http://"+host, "secret", body)
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
		items := listSortedItems(t, a, "")
		if len(items) != 1 {
			t.Fatal(items)
		}
		got := items[0]
		if got.Rotation != step.want || got.ID != item.ID || got.Ready || got.Trashed || !got.Dirty || !got.Edited || got.Revision == item.Revision {
			t.Fatalf("%s: %+v", step.action, got)
		}
		item = got
	}
}

func TestHTTPMigrateWithoutReady(t *testing.T) {
	for _, state := range []string{"new", "unchecked"} {
		t.Run(state, func(t *testing.T) {
			a := openTest(t, newFake())
			i := source(t, a)
			host := "127.0.0.1:8787"
			h := a.Handler(host)
			if state == "unchecked" {
				for _, action := range []string{"ready", "unreviewed"} {
					w := request(h, "POST", "/api/review", host, "http://"+host, "secret", `{"id":"`+i.ID+`","action":"`+action+`"}`)
					if w.Code != 200 {
						t.Fatalf("%s: %s", action, w.Body.String())
					}
				}
			}
			if onlyItem(t, a).Ready {
				t.Fatal("expected unreviewed item")
			}
			w := request(h, "POST", "/api/migrate", host, "http://"+host, "secret", `{"ids":["`+i.ID+`"]}`)
			if w.Code != 202 {
				t.Fatalf("migrate: %d %s", w.Code, w.Body.String())
			}
			waitJob(t, a)
			if got := onlyItem(t, a); !got.Migrated || got.ApprovalRevoked {
				t.Fatalf("migration: %+v", got)
			}
		})
	}
}

func TestHTTPReviewTrashAndRestore(t *testing.T) {
	cloud := newFake()
	a := openTest(t, cloud)
	i := source(t, a)
	host := "127.0.0.1:8787"
	h := a.Handler(host)
	post := func(path, body string, want int) {
		t.Helper()
		w := request(h, "POST", "/api/"+path, host, "http://"+host, "secret", body)
		if w.Code != want {
			t.Fatalf("%s: got %d, want %d: %s", path, w.Code, want, w.Body.String())
		}
	}
	review := func(action string) {
		t.Helper()
		post("review", `{"id":"`+i.ID+`","action":"`+action+`"}`, 200)
	}
	check := func(status string, want int) {
		t.Helper()
		w := request(h, "GET", "/api/items?status="+status, host, "", "", "")
		var result struct{ Items []Item }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Items) != want {
			t.Fatalf("status %q: %s", status, w.Body.String())
		}
	}
	batch := `{"ids":["` + i.ID + `"]}`
	check("unreviewed", 1)
	review("trash")
	review("restore")
	check("unreviewed", 1)
	review("ready")
	check("ready", 1)
	review("unreviewed")
	check("unreviewed", 1)
	post("edit", `{"ids":["`+i.ID+`"],"title":"Keep me"}`, 200)
	check("unreviewed", 1)
	review("ready")
	check("ready", 1)
	review("trash")
	check("", 0)
	check("pending", 0)
	check("ready", 0)
	check("trash", 1)
	post("migrate", batch, 409)
	review("restore")
	check("trash", 0)
	check("", 1)
	check("ready", 1)
	post("migrate", batch, 202)
	waitJob(t, a)
	if got := onlyItem(t, a); !got.Migrated || got.Title != "Keep me" {
		t.Fatalf("restored item: %+v", got)
	}
}

func TestHTTPUndoRedoCatalogChanges(t *testing.T) {
	a := openTest(t, newFake())
	first := source(t, a)
	second := Item{Asset: Asset{ID: strings.Repeat("b", 64), Name: "second.jpg", Title: "Second", Category: "Travel"}, Ready: true}
	if err := a.store.Put(second); err != nil {
		t.Fatal(err)
	}
	host := "127.0.0.1:8787"
	h := a.Handler(host)
	post := func(path, body string, want int) {
		t.Helper()
		w := request(h, "POST", "/api/"+path, host, "http://"+host, "", body)
		if w.Code != want {
			t.Fatalf("%s: got %d, want %d: %s", path, w.Code, want, w.Body.String())
		}
	}
	options := func() map[string]changeOption {
		t.Helper()
		w := request(h, "GET", "/api/items", host, "", "", "")
		var page struct{ Changes map[string]changeOption }
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		return page.Changes
	}
	replay := func(action string) {
		t.Helper()
		post("changes", `{"action":"`+action+`","id":"`+options()[action].ID+`"}`, 200)
	}
	get := func(id string) Item {
		t.Helper()
		item, err := a.store.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	post("edit", `{"ids":["`+first.ID+`","`+second.ID+`"],"category":"Family","tags":["Trip"]}`, 200)
	editID := options()["undo"].ID
	post("review", `{"id":"`+first.ID+`","action":"trash"}`, 200)
	post("changes", `{"action":"undo","id":"`+editID+`"}`, 409)
	replay("undo")
	if i := get(first.ID); i.Trashed || !i.Ready || i.Category != "Family" {
		t.Fatalf("undo trash: %+v", i)
	}
	replay("undo")
	if i := get(first.ID); i.Ready || i.Category != "" || i.Edited || i.Revision != first.Revision {
		t.Fatalf("undo edit: %+v", i)
	}
	if i := get(second.ID); !i.Ready || i.Category != "Travel" || i.Dirty {
		t.Fatalf("undo batch: %+v", i)
	}
	replay("redo")
	replay("redo")
	if !get(first.ID).Trashed || get(second.ID).Category != "Family" {
		t.Fatal("redo lost batch changes")
	}
	replay("undo")
	post("review", `{"id":"`+first.ID+`","action":"unreviewed"}`, 200)
	if options()["redo"].ID != "" {
		t.Fatal("new action retained redo")
	}
	replay("undo")
	if !get(first.ID).Ready {
		t.Fatal("undo readiness")
	}
	post("migrate", `{"ids":["`+first.ID+`"]}`, 202)
	waitJob(t, a)
	if len(options()) != 0 || !get(first.ID).Migrated {
		t.Fatal("migration must invalidate old snapshots")
	}
	post("changes", `{"action":"undo","id":"`+editID+`"}`, 409)
}

func TestHTTPGallerySizesAndBatchReview(t *testing.T) {
	a := openTest(t, nil)
	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	items := make([]Item, 641)
	ids := make([]string, len(items))
	for n := range items {
		ids[n] = fmt.Sprintf("%064x", n)
		items[n] = Item{Asset: Asset{ID: ids[n], Name: "photo.jpg", Title: "Photo"}}
	}
	items[0].Date = time.Date(1998, 3, 1, 0, 0, 0, 0, time.UTC)
	items[1].Date = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := a.store.PutMany(items); err != nil {
		t.Fatal(err)
	}
	check := func(query string, want int) {
		t.Helper()
		if got := len(listSortedItems(t, a, query)); got != want {
			t.Fatalf("%s: got %d items, want %d", query, got, want)
		}
	}
	w := request(h, "GET", "/api/items?after=2020-01-01&limit=1", host, "", "secret", "")
	var bounds struct{ FirstYear, LastYear int }
	if err := json.Unmarshal(w.Body.Bytes(), &bounds); err != nil {
		t.Fatal(err)
	}
	if bounds.FirstYear != 1998 || bounds.LastYear != 2024 {
		t.Fatalf("unexpected date bounds: %+v", bounds)
	}
	check("", 40)
	for _, size := range []int{39, 156, 636} {
		check(fmt.Sprintf("?limit=%d", size), size)
	}
	check("?limit=160", 160)
	check("?limit=640", 640)
	check("?limit=640&offset=640", 1)
	check("?limit=999999", 40)
	review := func(action string, selection []string, want int) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"ids": selection, "action": action})
		if err != nil {
			t.Fatal(err)
		}
		w := request(h, "POST", "/api/review", host, "http://"+host, "", string(body))
		if w.Code != want {
			t.Fatalf("%s: got %d, want %d: %s", action, w.Code, want, w.Body)
		}
	}
	undo := func() {
		t.Helper()
		id := a.changes.options()["undo"].ID
		w := request(h, "POST", "/api/changes", host, "http://"+host, "", `{"action":"undo","id":"`+id+`"}`)
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	review("ready", ids, 400)
	review("ready", []string{ids[0], strings.Repeat("f", 64)}, 409)
	check("?status=ready", 0)
	review("ready", ids[:640], 200)
	check("?status=ready&limit=640", 640)
	review("trash", ids[:640], 200)
	check("", 1)
	check("?status=trash&limit=640", 640)
	undo()
	check("?status=ready&limit=640", 640)
	undo()
	check("?status=ready", 0)
	review("trash", ids[:2], 200)
	review("restore", ids[:2], 200)
	check("?status=trash", 0)
	undo()
	check("?status=trash", 2)
}

func TestHTTPDuplicatesOnly(t *testing.T) {
	a := openTest(t, nil)
	var items []Item
	const photo = "\xff\xda\x00\x02pixels\xff\xd9"
	const video = "frames"
	for n, name := range []string{"photo.jpg", "clip.mov", "other/photo.jpg", "sunset.jpeg", "movie.mp4", "holiday.mov"} {
		data := fmt.Sprintf("\x00\x00\x00\x09free%d\x00\x00\x00\x0emdat%s", n, video)
		if n == 0 || n == 2 || n == 3 {
			data = fmt.Sprintf("\xff\xd8\xff\xe1\x00\x03%d%s", n, photo)
			if n == 2 {
				data = strings.Replace(data, "pixels", "unique", 1)
			}
		}
		if err := a.root.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := a.root.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		// Simulate an older catalog with no cached payloads.
		item := Item{Asset: Asset{ID: fmt.Sprintf("%x", sha256.Sum256([]byte(data))), Name: filepath.Base(name), Size: int64(len(data))}}
		item.Paths = []string{name}
		item.Date = time.Unix(int64(10-n), 0)
		items = append(items, item)
	}
	items[2].Paths = append(items[2].Paths, "missing/photo.jpg")
	items[0].Paths = append(items[0].Paths, "Album/a.jpg", "Solo/a.jpg", "Solo/b.jpg")
	items[3].Paths = append(items[3].Paths, "Album(1)/b.jpg")
	items[1].Paths = append(items[1].Paths, "Movies/a.mov")
	items[4].Paths = append(items[4].Paths, "Movies/b.mov")
	if err := a.store.PutMany(items); err != nil {
		t.Fatal(err)
	}
	check := func(extra string, want ...int) {
		t.Helper()
		got := listSortedItems(t, a, "?status=duplicates"+extra)
		if len(got) != len(want) {
			t.Fatalf("got %d duplicates, want %v", len(got), want)
		}
		for i, n := range want {
			if got[i].ID != items[n].ID {
				t.Fatalf("position %d: got %s, want item %d", i, got[i].ID, n)
			}
		}
	}
	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	review := func(action string, n int) {
		t.Helper()
		body := fmt.Sprintf(`{"action":%q,"id":%q}`, action, items[n].ID)
		w := request(h, "POST", "/api/review", host, "http://"+host, "", body)
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	want := []int{0, 3, 1, 4, 5}
	if fmt.Sprintf("%x", sha256.Sum256([]byte(video))) < fmt.Sprintf("%x", sha256.Sum256([]byte(photo))) {
		want = []int{1, 4, 5, 0, 3}
	}
	check("", want...)
	check("&limit=1&offset=1", want[1])
	check("&album=Album", 0, 3)
	wAlbums := request(h, "GET", "/api/items?status=duplicates&album=Movies", host, "", "", "")
	var choices struct {
		Albums  []string
		Matched int
	}
	if err := json.Unmarshal(wAlbums.Body.Bytes(), &choices); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(choices.Albums, []string{"Album", "Movies"}) || choices.Matched != 2 {
		t.Fatalf("duplicate albums: %+v", choices)
	}
	check("&q=sunset")
	check("&q=photo")
	review("trash", 3)
	check("", 1, 4, 5)
	// The browser requests progress before the results, including on a
	// restored filter. Count all active candidates before pagination.
	w := request(h, "GET", "/api/items?status=duplicates&progress=1&limit=1", host, "", "", "")
	if !w.Flushed || w.Result().Header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("expected a flushed progress stream, got %v", w.Header())
	}
	decoder := json.NewDecoder(w.Body)
	var updates []scanProgress
	for {
		var record struct {
			Progress *scanProgress
			Matched  int
			Items    []Item
		}
		if err := decoder.Decode(&record); err != nil {
			t.Fatal(err)
		}
		if record.Progress == nil {
			if record.Matched != 3 || len(record.Items) != 1 || record.Items[0].ID != items[1].ID {
				t.Fatalf("unexpected streamed result: %+v", record)
			}
			break
		}
		updates = append(updates, *record.Progress)
	}
	if len(updates) < 2 || updates[0].Checked != 0 || updates[0].File != "" ||
		updates[len(updates)-1] != (scanProgress{Checked: 5, Total: 5, Cached: 5, Groups: 1}) {
		t.Fatalf("unexpected progress: %+v", updates)
	}
	review("trash", 1)
	check("", 4, 5)
	review("trash", 4)
	check("")
	review("restore", 3)
	check("", 0, 3)
}

func TestHTTPAlbumFilterAndNumberSort(t *testing.T) {
	a := openTest(t, nil)
	var items []Item
	for n, title := range []string{
		"vacation(1)/vacation(17).jpg",
		"vacation/[UNSET](4).jpg",
		"Beach/beach(4).jpg",
		"vacation(1)/vacation(3).jpg",
		"vacation(1)/vacation(4).jpg",
		"vacation/[UNSET](20).jpg",
		"vacation(2)/movie(8)(10).mov",
		"vacation(3)/cloud(5).jpg",
		"vacation/hidden(4).jpg",
	} {
		item := Item{Asset: Asset{ID: fmt.Sprintf("%064x", n), Name: filepath.Base(title), Title: title}, Trashed: n == 8}
		if n != 7 {
			item.Paths = []string{"sources/first/" + title}
		}
		items = append(items, item)
	}
	items[2].Paths = append(items[2].Paths, "sources/second/vacation(1)/also(7).jpg")
	items[4].Title = "Manually renamed"
	if err := a.store.PutMany(items); err != nil {
		t.Fatal(err)
	}
	const host = "127.0.0.1:8787"
	w := request(a.Handler(host), "GET", "/api/items?source=first&album=vacation", host, "", "", "")
	var page struct {
		Albums  []string
		Matched int
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(page.Albums, []string{"Beach", "vacation"}) || page.Matched != 6 {
		t.Fatalf("unexpected album choices or count: %+v", page)
	}
	check := func(query string, want ...int) {
		t.Helper()
		got := listSortedItems(t, a, "?"+query)
		if len(got) != len(want) {
			t.Fatalf("%s got %d items, want %v", query, len(got), want)
		}
		for i, n := range want {
			if got[i].ID != items[n].ID {
				t.Fatalf("%s position %d got %q, want %q", query, i, got[i].Title, items[n].Title)
			}
		}
	}
	check("sort=album:asc", 2, 3, 1, 4, 7, 6, 0, 5)
	check("album=VACATION(1)&sort=album:asc", 3, 1, 4, 7, 2, 6, 0, 5)
	check("album=vacation&source=first&sort=album:desc", 5, 0, 6, 1, 4, 3)
	check("album=vacation&sort=album:asc&sort=title:asc&limit=2&offset=1", 4, 1)
	check("album=vacation&source=second", 2)
	check("album=vacation&status=trash", 8)
}

func TestHTTPAlbumChoicesByStatus(t *testing.T) {
	a := openTest(t, nil)
	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	var items []Item
	for n, folder := range []string{"Done", "Mixed", "Mixed(1)", "TrashOnly", "Cloud", "Other"} {
		items = append(items, Item{
			Asset: Asset{ID: fmt.Sprintf("%064x", n), Name: "photo.jpg"},
			Paths: []string{"sources/demo/" + folder + "/photo.jpg"},
			Ready: n == 0 || n == 1 || n == 4, Trashed: n == 3, Migrated: n == 4,
		})
	}
	if err := a.store.PutMany(items); err != nil {
		t.Fatal(err)
	}
	check := func(query string, want ...string) {
		t.Helper()
		w := request(h, "GET", "/api/items?limit=1&"+query, host, "", "", "")
		var result struct{ Albums []string }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(result.Albums, want) {
			t.Fatalf("%s: albums %v, want %v", query, result.Albums, want)
		}
	}
	check("", "Cloud", "Done", "Mixed", "Other")
	check("status=ready", "Done", "Mixed")
	check("status=migrated", "Cloud")
	check("status=trash", "TrashOnly")
	check("status=unreviewed&album=Mixed", "Mixed", "Other")
	w := request(h, "POST", "/api/review", host, "http://"+host, "", fmt.Sprintf(`{"action":"ready","id":%q}`, items[2].ID))
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	check("status=unreviewed&album=Mixed", "Other")
	check("status=ready", "Done", "Mixed")
}

func TestHTTPManualDuplicateLinks(t *testing.T) {
	a := openTest(t, nil)
	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	var ids []string
	for i := range 4 {
		id := fmt.Sprintf("%064x", i+1)
		ids = append(ids, id)
		item := Item{Asset: Asset{ID: id, Name: fmt.Sprintf("%d.png", i), Date: time.Unix(int64(4-i), 0)}}
		if err := a.store.Put(item); err != nil {
			t.Fatal(err)
		}
		// Two automatically matched items, two without accessible media.
		if i < 2 {
			if err := a.store.cachePayload(id, strings.Repeat("a", 64)); err != nil {
				t.Fatal(err)
			}
		}
	}
	review := func(action string, status int, selection ...string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"action": action, "ids": selection})
		if err != nil {
			t.Fatal(err)
		}
		w := request(h, "POST", "/api/review", host, "http://"+host, "", string(body))
		if w.Code != status {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body)
		}
	}
	check := func(want ...string) {
		t.Helper()
		got := listSortedItems(t, a, "?status=duplicates")
		if len(got) != len(want) {
			t.Fatalf("wanted %d items, got %+v", len(want), got)
		}
		for i, item := range got {
			if item.ID != want[i] || item.Dirty || item.Ready {
				t.Fatalf("unexpected item %+v", item)
			}
		}
	}
	review("mark-duplicates", 409, ids[0])
	review("unlink-duplicates", 409, ids[0])
	review("mark-duplicates", 400, ids[0], ids[0])
	review("mark-duplicates", 409, ids[2], strings.Repeat("f", 64))
	check(ids[:2]...)
	review("mark-duplicates", 200, ids[1], ids[2])
	check(ids[:3]...)
	review("mark-duplicates", 200, ids[2], ids[3])
	check(ids...)
	for _, action := range []string{"undo", "redo"} {
		change := a.changes.options()[action]
		body := fmt.Sprintf(`{"action":%q,"id":%q}`, action, change.ID)
		w := request(h, "POST", "/api/changes", host, "http://"+host, "", body)
		if w.Code != 200 {
			t.Fatal(w.Body)
		}
		if action == "undo" {
			check(ids[:3]...)
		} else {
			check(ids...)
		}
	}
	review("trash", 200, ids[2])
	check(ids[:2]...)
	review("mark-duplicates", 409, ids[3], ids[2])
	review("restore", 200, ids[2])
	check(ids...)
	review("unlink-duplicates", 200, ids[2], ids[3])
	review("unlink-duplicates", 200, ids[1], ids[2])
	check(ids[:2]...)

	review("mark-duplicates", 200, ids...)
	check(ids...)
	for _, item := range listSortedItems(t, a, "?status=duplicates") {
		if len(item.ManualDuplicates) != 3 || slices.Contains(item.ManualDuplicates, item.ID) {
			t.Fatalf("wrong links for %s: %v", item.ID, item.ManualDuplicates)
		}
	}
	review("trash", 200, ids[0])
	check(ids[1:]...)
	review("unlink-duplicates", 409, ids...)
	check(ids[1:]...)
	review("restore", 200, ids[0])
	review("unlink-duplicates", 200, ids[1:]...)
	check(ids...)
	review("unlink-duplicates", 200, ids...)
	check(ids[:2]...)
}
