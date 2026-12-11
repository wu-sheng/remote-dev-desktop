package web

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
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
