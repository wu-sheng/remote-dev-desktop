package codeview

import (
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// GET /desk-api/code-view/sessions stays as deployed: desktop pages opened before the File
// Workspaces menu read aoe's live session list, and other API callers, still use it. It lists
// every untrashed session of every profile once, as {id, title}, by title, then id.
func TestLegacySessionLabelList(t *testing.T) {
	s := newServer(t)
	var empty []sessionLabel
	if r := s.get(t, "/desk-api/code-view/sessions", &empty); r.StatusCode != http.StatusOK || empty == nil || len(empty) != 0 {
		t.Fatalf("with no sessions = %d %#v, want 200 []", r.StatusCode, empty)
	}

	dir := filepath.Join(s.base, "p")
	s.sessions("main",
		fakeSession{ID: "bbbbbbbbbbbbbbbb", Title: "Beta", Path: dir},
		fakeSession{ID: "aaaaaaaaaaaaaaaa", Title: "Alpha", Path: dir},
		fakeSession{ID: "dddddddddddddddd", Title: "Gone", Path: dir, Trashed: true},
		fakeSession{ID: "../escape", Title: "Bad id", Path: dir})
	s.sessions("work",
		fakeSession{ID: "cccccccccccccccc", Title: "Alpha", Path: dir},
		fakeSession{ID: "aaaaaaaaaaaaaaaa", Title: "Alpha", Path: dir})

	var got []sessionLabel
	r := s.get(t, "/desk-api/code-view/sessions", &got)
	if r.StatusCode != http.StatusOK || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("status %d, type %q", r.StatusCode, r.Header.Get("Content-Type"))
	}
	want := []sessionLabel{{"aaaaaaaaaaaaaaaa", "Alpha"}, {"cccccccccccccccc", "Alpha"}, {"bbbbbbbbbbbbbbbb", "Beta"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sessions = %+v, want %+v", got, want)
	}
}
