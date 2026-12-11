package web

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestPageScripts runs the page scripts' tests (testdata/*.test.js) with Node's test runner:
// the last-hour filter, aoe's grouping, the File Workspaces menu, the code panel and what the
// pages do across windows, on fixtures and a fake DOM; nothing is fetched. Without Node the
// test is skipped, except in CI, where it has to run.
func TestPageScripts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is needed to test the page scripts")
		}
		t.Skip("node not found: the page scripts are not tested")
	}
	files, err := filepath.Glob(filepath.Join("testdata", "*.test.js"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no page script tests: %v", err)
	}
	out, err := exec.Command(node, append([]string{"--test"}, files...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("node --test: %v\n%s", err, out)
	}
	if testing.Verbose() {
		t.Logf("%s", out)
	}
}

func TestDesktopCarriesItsScript(t *testing.T) {
	if bytes.Contains(Desktop, []byte(scriptMark)) || !bytes.Contains(Desktop, DesktopScript) {
		t.Fatal("the desktop page does not carry its File Workspaces script inline")
	}
	// The script is inlined in a <script> element of a page whose owner's name is filled in.
	low := strings.ToLower(string(DesktopScript))
	for _, bad := range []string{"</script", "<!--", ownerMark} {
		if strings.Contains(low, bad) {
			t.Errorf("the script has %q, which would break the page around it", bad)
		}
	}
}

// The desktop's code is reached through File Workspaces, a dropdown in the top bar, and
// through code links in the dashboard: there is no row of worktree links under the top bar.
func TestDesktopReachesCodeThroughFileWorkspaces(t *testing.T) {
	page := string(desktopPage)
	for _, gone := range []string{`id="codes"`, `class="codes"`, ".chip", "renderCodes", "loadSessionCode", "sessionRoots"} {
		if strings.Contains(page, gone) {
			t.Errorf("the page still has the worktree link row: %q", gone)
		}
	}
	btn := regexp.MustCompile(`<button [^>]*id="codeBtn"[^>]*>`).FindString(page)
	for _, attr := range []string{`aria-haspopup="dialog"`, `aria-expanded="false"`, `aria-controls="codepanel"`} {
		if !strings.Contains(btn, attr) {
			t.Errorf("the File Workspaces button lacks %s: %s", attr, btn)
		}
	}
	if !strings.Contains(page, `class="chev"`) || !strings.Contains(page, `.btn.dropdown[aria-expanded="true"] .chev`) {
		t.Error("the File Workspaces button shows no dropdown chevron")
	}
	for _, want := range []string{"#codepanel{position:fixed", `id="safeArea"`, "W.placeMenu(", "interceptCodeLinks(", "followSession("} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	// Rows show names, branches and paths in full, wrapped, never cut off with an ellipsis;
	// only the short "Viewed …" time stays on one line.
	rows := 0
	for _, line := range strings.Split(page, "\n") {
		if !regexp.MustCompile(`\.(codeitem|cmain|chead|cname|cpath|cfile|rfiles|rgroup)\b`).MatchString(line) {
			continue
		}
		rows++
		if strings.Contains(line, "ellipsis") || strings.Contains(line, "nowrap") && !strings.Contains(line, ".when{") {
			t.Errorf("a File Workspaces row style cuts text short: %s", line)
		}
	}
	if rows < 5 {
		t.Errorf("found %d File Workspaces row styles", rows)
	}
}
