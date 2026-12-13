package filegateway

import (
	"path/filepath"
	"testing"
)

// sharedOf returns the shared_path of one transfer in a list response, and whether it had one.
func sharedOf(t *testing.T, list map[string]any, id string) (string, bool) {
	t.Helper()
	for _, v := range list["transfers"].([]any) {
		m := v.(map[string]any)
		if m["id"] == id {
			s, ok := m["shared_path"].(string)
			return s, ok
		}
	}
	t.Fatalf("transfer %s not listed", id)
	return "", false
}

func TestSharedPathPersonalMount(t *testing.T) {
	x := newTest(t)
	m := x.must(201, "POST", P, "", map[string]any{"title": "Drop", "kind": "mount", "access": "both"})
	id := m["id"].(string)
	want := filepath.Join(x.root, "inbox", id)
	if m["shared_path"] != want {
		t.Fatalf("create shared_path = %v, want %s", m["shared_path"], want)
	}
	if _, ok := m["directory"]; ok {
		t.Fatalf("web view has directory: %v", m)
	}
	if got := x.must(200, "GET", P+"/"+id, "", nil)["shared_path"]; got != want {
		t.Fatalf("get shared_path = %v", got)
	}
	if got, _ := sharedOf(t, x.must(200, "GET", P, "", nil), id); got != want {
		t.Fatalf("list shared_path = %v", got)
	}

	// Unmounted: no path, in the action's answer, get and list.
	m = x.must(200, "POST", P+"/"+id+"/unmount", "", nil)
	if _, ok := m["shared_path"]; ok || m["status"] != "unmounted" {
		t.Fatalf("unmount view: %v", m)
	}
	if _, ok := x.must(200, "GET", P+"/"+id, "", nil)["shared_path"]; ok {
		t.Fatal("unmounted get has shared_path")
	}
	if _, ok := sharedOf(t, x.must(200, "GET", P, "", nil), id); ok {
		t.Fatal("unmounted list has shared_path")
	}

	// Remount: a new id and the new id's directory.
	m = x.must(200, "POST", P+"/"+id+"/mount", "", nil)
	nid := m["id"].(string)
	nwant := filepath.Join(x.root, "inbox", nid)
	if nid == id || m["shared_path"] != nwant || m["status"] != "active" {
		t.Fatalf("remount view: %v", m)
	}
	if got := x.must(200, "GET", P+"/"+nid, "", nil)["shared_path"]; got != nwant {
		t.Fatalf("remounted get shared_path = %v", got)
	}
}

func TestSharedPathPersonalUpload(t *testing.T) {
	x := newTest(t)
	id := x.must(201, "POST", P, "", map[string]any{"title": "Inbox", "kind": "upload", "access": "both"})["id"].(string)
	want := filepath.Join(x.root, "inbox", id)
	x.must(200, "PUT", P+"/"+id+"/files/a.txt", "", "a")
	if got := x.must(200, "GET", P+"/"+id, "", nil)["shared_path"]; got != want {
		t.Fatalf("active shared_path = %v", got)
	}
	m := x.must(200, "POST", P+"/"+id+"/complete", "", nil)
	if m["status"] != "completed" || m["shared_path"] != want {
		t.Fatalf("completed view: %v", m)
	}
	if got, _ := sharedOf(t, x.must(200, "GET", P, "", nil), id); got != want {
		t.Fatalf("completed list shared_path = %v", got)
	}
}

func TestSharedPathNeverForSessionsOrAgents(t *testing.T) {
	x := newTest(t)
	for _, body := range []map[string]any{
		{"title": "W", "kind": "mount", "access": "both"},
		{"title": "U", "kind": "upload", "access": "upload"},
		{"title": "D", "kind": "download", "access": "download"},
	} {
		m := x.must(201, "POST", Q, sessA, body)
		id := m["id"].(string)
		if _, ok := m["shared_path"]; ok || m["directory"] == "" {
			t.Fatalf("agent view: %v", m)
		}
		if body["kind"] == "download" {
			x.must(200, "PUT", Q+"/"+id+"/files/r.txt", sessA, "r")
			x.must(200, "POST", Q+"/"+id+"/complete", sessA, nil) // staging → active
		}
		m = x.must(200, "GET", P+"/"+id, "", nil)
		if _, ok := m["shared_path"]; ok {
			t.Fatalf("web view of a session transfer has shared_path: %v", m)
		}
		if _, ok := m["directory"]; ok {
			t.Fatalf("web view has directory: %v", m)
		}
		if _, ok := sharedOf(t, x.must(200, "GET", P, "", nil), id); ok {
			t.Fatal("web list of a session transfer has shared_path")
		}
		if _, ok := sharedOf(t, x.must(200, "GET", Q, sessA, nil), id); ok {
			t.Fatal("agent list has shared_path")
		}
	}
}

func TestSharedPathNotFromClient(t *testing.T) {
	x := newTest(t)
	for _, sess := range []string{"", sessA} {
		pre := P
		if sess != "" {
			pre = Q
		}
		x.must(400, "POST", pre, sess, map[string]any{"title": "t", "kind": "mount", "access": "both", "shared_path": "/tmp"})
	}
	if len(x.recs) != 0 {
		t.Fatalf("records created: %v", x.recs)
	}
}
