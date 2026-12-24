package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/memorychange"
)

func TestSignedInReview(t *testing.T) {
	fixture(t)
	path := "knowledge/global/review.md"
	s := &service{docs: map[string]string{path: "original"}, revision: "r"}
	h := &reviews{service: s}
	send := func(handler http.Handler, method string, edit memorychange.Edit, key string, confirm, origin bool, code int) string {
		t.Helper()
		body, _ := json.Marshal(object{"edit": edit, "ticket": key, "confirm": confirm})
		r := httptest.NewRequest("POST", "https://desk.test/memory-review/"+method, bytes.NewReader(body))
		if origin {
			r.Header.Set("Origin", "https://desk.test")
		}
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("X-Desk-Request", "1")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("got %d want %d: %s", w.Code, code, w.Body.String())
		}
		var reply struct{ Ticket string }
		_ = json.Unmarshal(w.Body.Bytes(), &reply)
		return reply.Ticket
	}
	edit := memorychange.Edit{Action: "update", Path: path, Base: pointID("original"), Text: "new"}
	prep := func(e memorychange.Edit) string { return send(h, "prepare", e, "", false, true, 200) }
	confirm := func(e memorychange.Edit, k string, code int) { send(h, "confirm", e, k, true, true, code) }
	send(h, "prepare", edit, "", false, false, 403)
	send(s, "confirm", edit, "", true, true, 204) // the MCP listener cannot approve
	confirm(edit, "", 409)
	k := prep(edit)
	other := edit
	other.Text = "altered"
	confirm(other, k, 409)
	confirm(edit, k, 409)
	send(h, "confirm", edit, prep(edit), false, true, 409)
	k = prep(edit)
	h.tickets[k] = ticket{digest: h.tickets[k].digest, expires: time.Now().Add(-time.Minute)}
	confirm(edit, k, 409)
	k = prep(edit)
	s.docs[path] = "concurrent edit"
	confirm(edit, k, 409)
	s.docs[path] = "original"
	other.Path = "cleanup/RUNBOOK.md"
	send(h, "prepare", other, "", false, true, 400)
	for _, dir := range []string{"state/approved", "state/pending"} {
		if files, _ := os.ReadDir(dir); len(files) != 0 {
			t.Fatal("wrote without confirmation", files)
		}
	}
	for _, e := range []memorychange.Edit{
		edit,
		{Path: "knowledge/org/api/new.md", Action: "add", Base: "new", Text: "new rule"},
		{Path: path, Action: "remove", Base: pointID("new")},
	} {
		k := prep(e)
		confirm(e, k, 202)
		confirm(e, k, 409)
		files, err := applyApproved(s.docs, func([]document) error { return nil })
		if err != nil || len(files.files) != 1 || s.docs[e.Path] != e.Text {
			t.Fatal(files, s.docs, err)
		}
		if err = os.Remove(files.files[0]); err != nil {
			t.Fatal(err)
		}
	}
	if _, exists := s.docs[path]; exists || slices.Contains(selected(s.docs, arguments{}), path) {
		t.Fatal("retired guidance is still active")
	}
}

func TestRemovalRequiresApprovalAndExactBase(t *testing.T) {
	fixture(t)
	const path = "knowledge/global/review.md"
	s := &service{docs: map[string]string{path: "old", "cleanup/RUNBOOK.md": "job"}, revision: "r"}
	for _, a := range []arguments{
		{Path: path, Action: "remove"},
		{Path: path, Action: "remove", Base: pointID("stale")},
		{Path: path, Base: pointID("old")},
		{Path: path, Action: "remove", Base: pointID("old"), Text: "placeholder"},
		{Path: "knowledge/global/absent.md", Action: "remove", Base: "new"},
		{Path: "cleanup/RUNBOOK.md", Action: "remove", Base: pointID("job")},
	} {
		if _, err := s.call("memory_propose", a); err == nil {
			t.Fatal("invalid deletion accepted", a)
		}
	}
	if _, err := s.call("memory_propose", arguments{Path: path, Action: "remove", Base: pointID("old")}); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir("state/pending")
	if err != nil || len(files) != 1 || s.docs[path] != "old" {
		t.Fatal("expected a pending proposal only", files, err)
	}
	file := files[0].Name()
	if err = os.Rename("state/pending/"+file, "state/approved/"+file); err != nil {
		t.Fatal(err)
	}
	s.docs[path] = "changed"
	batch, err := applyApproved(s.docs, func([]document) error { return nil })
	if err != nil || len(batch.removals) != 0 || s.docs[path] != "changed" {
		t.Fatal("stale removal applied", batch, err)
	}
	if _, err = os.Stat("state/conflicts/" + file); err != nil {
		t.Fatal(err)
	}
}
