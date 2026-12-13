package transfers

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

var linkPattern = regexp.MustCompile(`"link": "https://remotedev\.ws/desktop\?transfer=([0-9a-f]{32})"`)

func TestToolsAreListed(t *testing.T) {
	w := newWorld(t)
	a := newAgent(t, w, newFiles(t), sessLive)
	r := a.rpc(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	var names []string
	for _, tl := range r[0]["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	got := strings.Join(names, ",")
	for _, n := range []string{"code_view_link", "file_mount", "file_unmount", "file_list", "file_request_upload",
		"file_request_download", "file_request_status", "file_request_cancel", "file_link"} {
		if !strings.Contains(","+got+",", ","+n+",") {
			t.Errorf("tools/list lacks %s: %s", n, got)
		}
	}
}

// Every tool is called for the agent's own live session, or not at all.
func TestToolsNeedTheCallersLiveSession(t *testing.T) {
	w := newWorld(t)
	f := newFiles(t)
	calls := map[string]any{
		"file_mount":            map[string]any{"title": "x"},
		"file_unmount":          map[string]any{"id": strings.Repeat("1", 32)},
		"file_list":             map[string]any{},
		"file_request_upload":   map[string]any{"title": "x"},
		"file_request_download": map[string]any{"title": "x", "root": w.main, "files": []string{"README.md"}},
		"file_request_status":   map[string]any{"id": strings.Repeat("1", 32)},
		"file_request_cancel":   map[string]any{"id": strings.Repeat("1", 32)},
		"file_link":             map[string]any{"id": strings.Repeat("1", 32)},
	}
	for _, sess := range []string{"", sessArchived, "dddddddddddddddd"} {
		a := newAgent(t, w, f, sess)
		for name, args := range calls {
			if text, isErr := a.call(name, args); !isErr {
				t.Errorf("session %q: %s succeeded: %s", sess, name, text)
			}
		}
	}
	if c := f.seen(); len(c) != 0 {
		t.Fatalf("the service was called without a live session: %+v", c)
	}
}

// No tool takes a session or a destination: such arguments are refused, not ignored.
func TestToolsRefuseSessionAndPathArguments(t *testing.T) {
	w := newWorld(t)
	f := newFiles(t)
	a := newAgent(t, w, f, sessLive)
	for name, args := range map[string]any{
		"file_list":           map[string]any{"session_id": sessOther},
		"file_request_upload": map[string]any{"title": "x", "session_id": sessOther},
		"file_mount":          map[string]any{"title": "x", "directory": "/tmp/x"},
		"file_request_status": map[string]any{"id": strings.Repeat("1", 32), "session": sessOther},
	} {
		text, isErr := a.call(name, args)
		if !isErr || !strings.Contains(text, "always this agent's own") {
			t.Errorf("%s with %v = %v %s", name, args, isErr, text)
		}
	}
	if len(f.seen()) != 0 {
		t.Fatal("the service was called")
	}
}

func TestRequestUploadIsMadeForTheCallersSession(t *testing.T) {
	w := newWorld(t)
	f := newFiles(t)
	a := newAgent(t, w, f, sessLive)
	text, isErr := a.call("file_request_upload", map[string]any{"title": "Logs", "min_files": 2, "max_files": 3,
		"extensions": []string{"TXT", ".log"}, "sensitive": true, "ttl_hours": 12})
	if isErr || !linkPattern.MatchString(text) {
		t.Fatalf("upload request: %v %s", isErr, text)
	}
	c := f.seen()
	if len(c) != 1 || c[0].Method != http.MethodPost || c[0].Path != ControlPrefix || c[0].Header.Get(SessionHeader) != sessLive {
		t.Fatalf("calls: %+v", c)
	}
	var body map[string]any
	must(t, json.Unmarshal(c[0].Body, &body))
	if body["kind"] != "upload" || body["access"] != "upload" || body["session_title"] != "AI agent monitoring" ||
		body["min_files"] != 2.0 || body["max_files"] != 3.0 || body["sensitive"] != true || body["ttl_hours"] != 12.0 {
		t.Errorf("create body: %s", c[0].Body)
	}
	if ext, _ := json.Marshal(body["extensions"]); string(ext) != `[".txt",".log"]` {
		t.Errorf("extensions: %s", ext)
	}
	for _, args := range []map[string]any{
		{"title": "x", "sensitive": true, "ttl_hours": 25},
		{"title": "x", "ttl_hours": 337},
		{"title": "x", "min_files": 5, "max_files": 2},
		{"title": "x", "max_files": 201},
		{"title": "x", "min_files": 201},
		{"title": "x", "max_files": 51, "extensions": []string{".csv"}},
		{"title": "x", "extensions": []string{"../x"}},
		{"title": "bad\x1b[31m"},
		{"title": "x", "access": "download"},
		{"title": "x", "access": "upload"}, // not advertised, so not taken either
		{"title": "x", "access": "both"},
	} {
		if text, isErr := a.call("file_request_upload", args); !isErr {
			t.Errorf("%v accepted: %s", args, text)
		}
	}
	if len(f.seen()) != 1 {
		t.Error("an invalid request reached the service")
	}
}

// Above 50 files the request is met by one archive: it needs .zip accepted, and says so.
func TestRequestUploadAboveTheFileLimitNeedsAnArchive(t *testing.T) {
	w := newWorld(t)
	f := newFiles(t)
	a := newAgent(t, w, f, sessLive)
	for _, args := range []map[string]any{
		{"title": "x", "max_files": 120},
		{"title": "x", "max_files": 51, "extensions": []string{".csv", "zip"}},
	} {
		text, isErr := a.call("file_request_upload", args)
		if isErr || !strings.Contains(text, "at most 50 files one by one") || !strings.Contains(text, "one .zip archive") {
			t.Errorf("%v: %v %s", args, isErr, text)
		}
	}
	text, isErr := a.call("file_request_upload", map[string]any{"title": "x", "max_files": 51, "extensions": []string{".csv"}})
	if !isErr || !strings.Contains(text, "add .zip") {
		t.Errorf("max_files 51 without .zip: %v %s", isErr, text)
	}
	text, isErr = a.call("file_request_upload", map[string]any{"title": "x", "max_files": 50})
	if isErr || strings.Contains(text, ".zip") {
		t.Errorf("max_files 50: %v %s", isErr, text)
	}
	c := f.seen()
	if len(c) != 3 {
		t.Fatalf("calls: %d", len(c))
	}
	for _, call := range c {
		var body map[string]any
		must(t, json.Unmarshal(call.Body, &body))
		if body["access"] != "upload" {
			t.Errorf("access %v: %s", body["access"], call.Body)
		}
	}
	var desc string
	for _, tl := range Tools(ToolOptions{}) {
		if tl.Name == "file_request_upload" {
			b, err := json.Marshal(tl.InputSchema)
			must(t, err)
			desc = tl.Description + string(b)
			if _, ok := tl.InputSchema["properties"].(map[string]any)["access"]; ok {
				t.Error("the schema still offers access")
			}
		}
	}
	if !strings.Contains(desc, "one .zip archive") || !strings.Contains(desc, "at most 50 files one by one") {
		t.Errorf("the tool does not explain the archive: %s", desc)
	}
	if !strings.Contains(desc, "min_files above 50") || !strings.Contains(desc, "exactly one .zip archive, not loose files") {
		t.Errorf("the tool does not explain a min_files above 50: %s", desc)
	}
}

// A min_files above 50 is met only by exactly one .zip archive, as in the gateway and the web UI.
func TestRequestUploadMinAboveTheFileLimitIsOneArchive(t *testing.T) {
	w := newWorld(t)
	f := newFiles(t)
	a := newAgent(t, w, f, sessLive)
	for _, args := range []map[string]any{
		{"title": "x", "min_files": 51},
		{"title": "x", "min_files": 51, "max_files": 51},
		{"title": "x", "min_files": 51, "max_files": 200, "extensions": []string{".csv", ".zip"}},
		{"title": "x", "min_files": 200},
	} {
		text, isErr := a.call("file_request_upload", args)
		if isErr || !linkPattern.MatchString(text) || !strings.Contains(text, "exactly one .zip archive, not loose files") {
			t.Errorf("%v: %v %s", args, isErr, text)
		}
	}
	c := f.seen()
	if len(c) != 4 {
		t.Fatalf("calls: %d", len(c))
	}
	var body map[string]any
	must(t, json.Unmarshal(c[0].Body, &body))
	// max_files is left for the gateway to default to min_files.
	if body["min_files"] != 51.0 || body["access"] != "upload" {
		t.Errorf("create body: %s", c[0].Body)
	}
	if v, ok := body["max_files"]; ok && v != 0.0 && v != 51.0 {
		t.Errorf("max_files %v: %s", v, c[0].Body)
	}
	for _, args := range []map[string]any{
		{"title": "x", "min_files": 201},
		{"title": "x", "min_files": 51, "max_files": 201},
		{"title": "x", "min_files": 51, "max_files": 50},
		{"title": "x", "min_files": 51, "extensions": []string{".csv"}},
		{"title": "x", "min_files": 51, "access": "both"},
	} {
		if text, isErr := a.call("file_request_upload", args); !isErr {
			t.Errorf("%v accepted: %s", args, text)
		}
	}
	text, isErr := a.call("file_request_upload", map[string]any{"title": "x", "min_files": 51, "extensions": []string{".csv"}})
	if !isErr || !strings.Contains(text, "exactly one .zip archive") || !strings.Contains(text, "add .zip") {
		t.Errorf("min_files 51 without .zip: %v %s", isErr, text)
	}
	if len(f.seen()) != 4 {
		t.Error("an invalid request reached the service")
	}
}

func TestStatusGivesPathsNotContents(t *testing.T) {
	w := newWorld(t)
	f := newFiles(t)
	a := newAgent(t, w, f, sessLive)
	text, _ := a.call("file_request_upload", map[string]any{"title": "Logs"})
	id := linkPattern.FindStringSubmatch(text)[1]
	f.mu.Lock()
	f.transfers[id].Status = "completed"
	f.transfers[id].Files = []File{{Name: "a.txt", Size: 3}, {Name: "../evil", Size: 1}}
	f.mu.Unlock()
	text, isErr := a.call("file_request_status", map[string]any{"id": id})
	dir := "/home/u/.local/share/remote-dev-desktop/transfers/sessions/" + sessLive + "/" + id
	if isErr || !strings.Contains(text, `"path": "`+dir+`/a.txt"`) || strings.Contains(text, "evil") || !strings.Contains(text, `"completed"`) {
		t.Fatalf("status: %s", text)
	}
	// Another session cannot see it, and a link is only given for its own transfer.
	if text, isErr := newAgent(t, w, f, sessOther).call("file_request_status", map[string]any{"id": id}); !isErr {
		t.Fatalf("another session's status: %s", text)
	}
	if text, isErr := a.call("file_link", map[string]any{"id": id}); isErr || text != site+"/desktop?transfer="+id {
		t.Fatalf("link: %s", text)
	}
	// A service that answers with another session's transfer is not believed.
	f.mu.Lock()
	f.foreign = true
	f.mu.Unlock()
	if text, isErr := a.call("file_request_status", map[string]any{"id": id}); !isErr {
		t.Fatalf("foreign transfer accepted: %s", text)
	}
}

func TestMountUnmountAndRemount(t *testing.T) {
	w := newWorld(t)
	f := newFiles(t)
	a := newAgent(t, w, f, sessLive)
	text, isErr := a.call("file_mount", map[string]any{"title": "Shared"})
	if isErr {
		t.Fatal(text)
	}
	id := linkPattern.FindStringSubmatch(text)[1]
	if text, isErr := a.call("file_unmount", map[string]any{"id": id}); isErr || !strings.Contains(text, `"unmounted"`) {
		t.Fatalf("unmount: %s", text)
	}
	text, isErr = a.call("file_mount", map[string]any{"id": id})
	m := linkPattern.FindStringSubmatch(text)
	if isErr || m == nil || m[1] == id {
		t.Fatalf("remount kept the id or failed: %s", text)
	}
	if text, isErr := a.call("file_mount", map[string]any{"id": id, "title": "x"}); !isErr {
		t.Fatalf("id with other arguments: %s", text)
	}
	if text, isErr := a.call("file_request_cancel", map[string]any{"id": m[1]}); isErr {
		t.Fatal(text)
	}
	if text, _ := a.call("file_list", map[string]any{}); strings.Contains(text, m[1]) {
		t.Fatalf("cancelled transfer still listed: %s", text)
	}
}

func TestRequestDownloadCopiesASnapshot(t *testing.T) {
	w := newWorld(t)
	f := newFiles(t)
	a := newAgent(t, w, f, sessLive)
	a.cwd = filepath.Join(w.main, "docs")
	text, isErr := a.call("file_request_download", map[string]any{"title": "Report", "root": "..",
		"files": []string{"docs/report.csv", filepath.Join(w.main, "README.md")}})
	if isErr || !linkPattern.MatchString(text) {
		t.Fatalf("download: %s", text)
	}
	var puts []string
	last := ""
	for _, c := range f.seen() {
		if c.Header.Get(SessionHeader) != sessLive {
			t.Errorf("call without the session: %+v", c)
		}
		if c.Method == http.MethodPut {
			puts = append(puts, strings.TrimPrefix(c.Path, ControlPrefix)[33:]+"="+string(c.Body))
		}
		last = c.Method + " " + c.Path
	}
	if strings.Join(puts, ";") != "/files/report.csv=a,b\n1,2\n;/files/README.md=hello\n" || !strings.HasSuffix(last, "/complete") {
		t.Fatalf("puts %q, last %s", puts, last)
	}
}

func TestRequestDownloadRefusesUnsafeSources(t *testing.T) {
	w := newWorld(t)
	f := newFiles(t)
	a := newAgent(t, w, f, sessLive)
	must(t, os.Symlink(filepath.Join(w.outside, "secret.txt"), filepath.Join(w.main, "link.txt")))
	must(t, os.Symlink(w.outside, filepath.Join(w.main, "linkdir")))
	must(t, syscall.Mkfifo(filepath.Join(w.main, "fifo"), 0o600))
	writeFile(t, filepath.Join(w.main, "sub", "README.md"), "dup\n")
	// A hard link in the checkout to a file outside it, and one between two files inside it.
	must(t, os.Link(filepath.Join(w.outside, "secret.txt"), filepath.Join(w.main, "hard.txt")))
	writeFile(t, filepath.Join(w.main, "twin-a.txt"), "twin\n")
	must(t, os.Link(filepath.Join(w.main, "twin-a.txt"), filepath.Join(w.main, "twin-b.txt")))
	for _, tc := range []struct {
		root  string
		files []string
	}{
		{w.main, []string{"link.txt"}},
		{w.main, []string{"hard.txt"}},
		{w.main, []string{"twin-a.txt"}},
		{w.main, []string{"linkdir/secret.txt"}},
		{w.main, []string{"fifo"}},
		{w.main, []string{"docs"}},
		{w.main, []string{".git/config"}},
		{w.main, []string{"../outside/secret.txt"}},
		{w.main, []string{filepath.Join(w.outside, "secret.txt")}},
		{w.main, []string{"README.md", "sub/README.md"}},
		{w.main, []string{"missing"}},
		{w.other, []string{"README.md"}},    // another session's repository
		{w.outside, []string{"secret.txt"}}, // not a checkout of the session
		{w.home, []string{".ssh/id_ed25519"}},
		{"/etc", []string{"passwd"}},
	} {
		if text, isErr := a.call("file_request_download", map[string]any{"title": "x", "root": tc.root, "files": tc.files}); !isErr {
			t.Errorf("%s %v accepted: %s", tc.root, tc.files, text)
		}
	}
	if c := f.seen(); len(c) != 0 {
		t.Fatalf("an unsafe download reached the service: %+v", c)
	}
}

func TestRequestDownloadIsRemovedWhenACopyFails(t *testing.T) {
	w := newWorld(t)
	f := newFiles(t)
	f.failPut = "README.md"
	a := newAgent(t, w, f, sessLive)
	text, isErr := a.call("file_request_download", map[string]any{"title": "x", "root": ".", "files": []string{"docs/report.csv", "README.md"}})
	if !isErr || !strings.Contains(text, "nothing was offered") {
		t.Fatalf("failed copy: %s", text)
	}
	c := f.seen()
	if last := c[len(c)-1]; last.Method != http.MethodDelete {
		t.Fatalf("the staged download was not removed: %+v", last)
	}
	if len(f.transfers) != 0 {
		t.Fatal("a staged download is left")
	}
}

// A session launched in the home directory may offer files of a project under it, never of
// the home directory itself or its credentials.
func TestHomeSessionOffersItsProjects(t *testing.T) {
	w := newWorld(t)
	f := newFiles(t)
	a := newAgent(t, w, f, sessHome)
	a.cwd = w.home
	if text, isErr := a.call("file_request_download", map[string]any{"title": "x", "root": "proj", "files": []string{"README.md"}}); isErr {
		t.Fatalf("home project refused: %s", text)
	}
	n := len(f.seen())
	for _, tc := range [][2]string{{".", ".ssh/id_ed25519"}, {".ssh", "id_ed25519"}, {w.home, "proj/README.md"}, {"proj/.git", "config"}} {
		if text, isErr := a.call("file_request_download", map[string]any{"title": "x", "root": tc[0], "files": []string{tc[1]}}); !isErr {
			t.Errorf("%v accepted: %s", tc, text)
		}
	}
	if len(f.seen()) != n {
		t.Fatal("a refused download reached the service")
	}
}

func TestToolsReportAServiceThatIsDown(t *testing.T) {
	w := newWorld(t)
	a := &agent{t: t, w: w, session: sessLive, cwd: w.main,
		tools: Tools(ToolOptions{Client: NewClient(filepath.Join(socketDir(t), "files.sock"))})}
	if text, isErr := a.call("file_list", map[string]any{}); !isErr || !strings.Contains(text, "not running") {
		t.Fatalf("offline: %s", text)
	}
}

func TestSingleLink(t *testing.T) {
	dir := t.TempDir()
	one := filepath.Join(dir, "one")
	writeFile(t, one, "x")
	fi, err := os.Lstat(one)
	must(t, err)
	if !singleLink(fi) {
		t.Error("a file with one link refused")
	}
	must(t, os.Link(one, filepath.Join(dir, "two")))
	if fi, _ = os.Lstat(one); singleLink(fi) {
		t.Error("a file with two links accepted")
	}
	if fi, _ = os.Lstat(dir); singleLink(fi) {
		t.Error("a directory accepted")
	}
}
