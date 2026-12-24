package web

import (
	"regexp"
	"strings"
	"testing"
)

// Memory is one of the top bar's tools (in Menu on phones) that opens a dialog. It closes with
// the other menus, and each of them closes it.
func TestDesktopHasMemory(t *testing.T) {
	page := string(desktopPage)
	nav := regexp.MustCompile(`(?s)<nav id="features"[^>]*>.*?</nav>`).FindString(page)
	btn := regexp.MustCompile(`<button [^>]*id="memBtn"[^>]*>.*?</button>`).FindString(nav)
	for _, attr := range []string{`type="button"`, `aria-haspopup="dialog"`, `aria-expanded="false"`, `aria-controls="mempanel"`, `aria-label="Memory"`, `>Memory<`} {
		if !strings.Contains(btn, attr) {
			t.Errorf("the Memory button lacks %s: %s", attr, btn)
		}
	}
	if !strings.Contains(page, `<div id="mempanel" role="dialog" aria-labelledby="memTitle" tabindex="-1"></div>`) {
		t.Error("the Memory view is no labelled dialog")
	}
	// Each of the other menus and panels closes Memory as it opens; Memory's own button is the
	// one line of these that does not.
	openers, open := 0, []string{}
	for _, line := range strings.Split(page, "\n") {
		if strings.Contains(line, "closePanel();") && strings.Contains(line, "closeDemos();") || strings.Contains(line, "closeMenu(); closeCode();") ||
			strings.Contains(line, "closePanel();") && strings.Contains(line, "closeTransfers();") {
			if openers++; !strings.Contains(line, "closeMemory();") {
				open = append(open, strings.TrimSpace(line))
			}
		}
	}
	if openers != 10 || len(open) != 1 {
		t.Errorf("%d openers, and these leave Memory open: %q", openers, open)
	}
	for _, want := range []string{
		"DeskMemory.createMemoryPanel(", "if (document.activeElement === frame) closeMemory();", "closeMemory(true);",
		"if (!memPanel.contains(e.target) && e.target.isConnected !== false) closeMemory();", `memPanel.classList.contains("open") ||`,
		"openSession: function (id) { closeMemory(); openSession(id); }", "shown(memBtn) ? memBtn : menuToggle",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}

// The page's script can only ask and search through the desktop's memory API, and start work
// through aoe's. It builds no HTML from text, and never asks aoe to approve hooks or to run an
// agent without its permission prompts.
func TestMemoryScriptKeepsItsLimits(t *testing.T) {
	script := string(MemoryScript)
	posts := regexp.MustCompile(`\bpost\(([^,]+),`).FindAllStringSubmatch(script, -1)
	var to []string
	for _, p := range posts {
		if p[1] != "url" {
			to = append(to, p[1])
		}
	}
	if got := strings.Join(to, " | "); got != `API + "/ask" | API + "/search"` {
		t.Errorf("the page posts to %s", got)
	}
	if n := strings.Count(script, `method: "POST"`); n != 2 {
		t.Errorf("%d POSTs in the script, want the memory API's and aoe's new session", n)
	}
	for _, want := range []string{`yolo_mode: false`, `"X-Desk-Request": "1"`, `a.rel = "noopener noreferrer"`} {
		if !strings.Contains(script, want) {
			t.Errorf("desktop-memory.js lacks %q", want)
		}
	}
	for _, bad := range []string{"innerHTML", "insertAdjacentHTML", "document.write", "eval(", "yolo_mode: true", "trust_hooks", "agent_hooks_trust",
		`method: "PUT"`, `method: "PATCH"`, `method: "DELETE"`, "sendBeacon", "WebSocket"} {
		if strings.Contains(script, bad) {
			t.Errorf("desktop-memory.js has %q", bad)
		}
	}
}
