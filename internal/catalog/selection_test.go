package catalog

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func catalogRequest(t *testing.T, a *App, path string, body any, want int, result any) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	method := "POST"
	if body == nil {
		method = "GET"
	}
	w := request(a.Handler(resumeHost), method, "/api/"+path, resumeHost, "http://"+resumeHost, "", string(data))
	if w.Code != want {
		t.Fatalf("%s returned %d: %.200s", path, w.Code, w.Body.String())
	}
	if result != nil {
		if err := json.Unmarshal(w.Body.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
}

func syntheticSelection(t *testing.T, a *App, count int) filterSelection {
	t.Helper()
	items := make([]Item, count)
	for n := range items {
		items[n].Asset = Asset{ID: fmt.Sprintf("%064x", n), Name: "match.png", Size: 3, Title: fmt.Sprintf("%06d", n), Revision: "original"}
	}
	if err := a.store.PutMany(items); err != nil {
		t.Fatal(err)
	}
	var snapshot filterSelection
	catalogRequest(t, a, "selection/all?q=match&sort=title:asc&offset=80&limit=40", struct{}{}, 200, &snapshot)
	if len(snapshot.Rows) != count || snapshot.Rows[0].ID != items[0].ID {
		t.Fatal("selection lost matches or order")
	}
	return snapshot
}

func TestFilteredSelectionUndoBoundary(t *testing.T) {
	a := openTest(t, nil)
	snapshot := syntheticSelection(t, a, undoLimit+1)
	ref := selectionRef{Token: snapshot.Token, Excluded: make([]byte, (len(snapshot.Rows)+7)/8)}
	review := struct {
		selectionRef
		Action string
	}{ref, "ready"}
	catalogRequest(t, a, "review", review, 400, nil)
	review.Excluded[0] = 1
	catalogRequest(t, a, "review", review, 200, nil)
	undo := a.changes.options()["undo"]
	if undo.ID == "" {
		t.Fatal("missing undo at limit")
	}
	catalogRequest(t, a, "changes", map[string]string{"action": "undo", "id": undo.ID}, 200, nil)
	review.Excluded[0] = 0
	review.Confirmed = true
	review.Action = "mark-duplicates"
	catalogRequest(t, a, "review", review, 400, nil)
	review.Action = "trash"
	catalogRequest(t, a, "review", review, 200, nil)
	if len(a.changes.options()) != 0 {
		t.Fatal("large action preserved history")
	}
	review.Action = "restore"
	catalogRequest(t, a, "review", review, 200, nil)
	edit := struct {
		selectionRef
		metadataEdit
	}{ref, metadataEdit{Bulk: &bulkLabelEdit{}, Category: "Trip", Tags: []string{"test"}}}
	catalogRequest(t, a, "edit", edit, 400, nil)
	edit.Confirmed = true
	catalogRequest(t, a, "edit", edit, 200, nil)
	var labels struct {
		Category string
		Counts   map[string]int
	}
	catalogRequest(t, a, "selection/labels", ref, 200, &labels)
	if labels.Category != "Trip" || labels.Counts["test"] != undoLimit+1 {
		t.Fatalf("labels: %+v", labels)
	}
}

func TestMigrationControlAtCheckpoint(t *testing.T) {
	for _, command := range []string{"pause", "stop", "continue"} {
		t.Run(command, func(t *testing.T) {
			cloud := &pausedMigration{fakeCloud: newFake(), waiting: make(chan struct{}), resume: make(chan struct{})}
			a := openTest(t, cloud)
			first := source(t, a)
			first.Name = "first.png"
			other := Item{Asset: Asset{ID: fmt.Sprintf("%064x", 2), Name: "other.png", Size: 2}}
			if err := a.store.PutMany([]Item{first, other}); err != nil {
				t.Fatal(err)
			}
			submitMigration(t, a, []string{first.ID, other.ID}, "", http.StatusAccepted)
			<-cloud.waiting
			control := map[string]string{"job": "stale", "action": "pause"}
			catalogRequest(t, a, "migrations/control", control, 409, nil)
			control["job"] = a.jobState().ID
			if command == "continue" {
				catalogRequest(t, a, "migrations/control", control, 202, nil)
			}
			control["action"] = command
			catalogRequest(t, a, "migrations/control", control, 202, nil)
			close(cloud.resume)
			waitJob(t, a)
			job := a.jobState()
			item, err := a.store.Get(first.ID)
			if err != nil || !item.Migrated || len(cloud.records) != 1 {
				t.Fatal("missing current checkpoint")
			}
			pending := pendingBatches(t, a)
			if command == "continue" {
				if job.Done != 2 || job.Interruption != "" {
					t.Fatalf("did not continue: %+v", job)
				}
				return
			}
			if job.Interruption != command || job.Done != 1 || job.Error != "" {
				t.Fatalf("unexpected job: %+v", job)
			}
			if command == "stop" {
				if len(pending) != 0 {
					t.Fatal("stop left pending items")
				}
				return
			}
			if len(pending) != 1 || pending[0].Count != 1 || pending[0].Items[0].ID != other.ID {
				t.Fatal("wrong paused queue")
			}
			catalogRequest(t, a, "migrations/discard", map[string]string{"batch": pending[0].ID}, 202, nil)
			if len(pendingBatches(t, a)) != 0 {
				t.Fatal("did not discard")
			}
		})
	}
}

func TestFilterMigrationFortyThousand(t *testing.T) {
	cloud := &pausedMigration{fakeCloud: newFake(), waiting: make(chan struct{}), resume: make(chan struct{})}
	a := openTest(t, cloud)
	snapshot := syntheticSelection(t, a, 40000)
	first := snapshot.Rows[0].ID
	// Change filter membership after capture. The first item should still run.
	if err := a.store.Put(Item{Asset: Asset{ID: first, Name: "first.png", Size: 3}}); err != nil {
		t.Fatal(err)
	}
	ref := selectionRef{Token: snapshot.Token, Excluded: make([]byte, 5000)}
	ref.Excluded[0] = 2
	catalogRequest(t, a, "migrate", ref, 400, nil)
	ref.Confirmed = true
	catalogRequest(t, a, "migrate", ref, 202, nil)
	<-cloud.waiting
	var status struct{ Job Job }
	catalogRequest(t, a, "status", nil, 200, &status)
	if status.Job.Remaining != 39999 || status.Job.MigratingID != first || len(status.Job.MigratingIDs) != 0 {
		t.Fatal("incorrect compact status")
	}
	control := map[string]string{"job": status.Job.ID, "action": "pause"}
	catalogRequest(t, a, "migrations/control", control, 202, nil)
	cloud.resume <- struct{}{}
	waitJob(t, a)
	pending := pendingBatches(t, a)
	if len(pending) != 1 || pending[0].Count != 39999 || len(pending[0].Items) != 100 || pending[0].Items[1].ID != snapshot.Rows[2].ID {
		t.Fatal("lost retry or exclusion")
	}
	catalogRequest(t, a, "migrate", map[string]string{"resume": pending[0].ID}, 202, nil)
	<-cloud.waiting
	control["job"] = a.jobState().ID
	control["action"] = "stop"
	catalogRequest(t, a, "migrations/control", control, 202, nil)
	close(cloud.resume)
	waitJob(t, a)
	if a.jobState().Total != 39999 || len(pendingBatches(t, a)) != 0 {
		t.Fatal("incomplete resume or discard")
	}
}
