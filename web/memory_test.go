package web

import (
	"regexp"
	"strings"
	"testing"
)

// The Agents dialog owns all three tabs, including their focus and close controls.
func TestDesktopHasUnifiedMemory(t *testing.T) {
	page := string(desktopPage)
	if strings.Contains(page, "memBtn") || strings.Contains(page, "closeMemory(") {
		t.Error("Memory still has its own toolbar button or dialog")
	}
	panel := regexp.MustCompile(`(?s)<div id="panel".*?</section>\s*</div>`).FindString(page)
	for _, want := range []string{
		`role="dialog" aria-label="Agents"`, `role="tablist" aria-label="Agent views"`,
		`id="memoryTab" type="button" role="tab" aria-controls="mempanel" tabindex="-1" aria-selected="false">Unified Memory</button>`,
		`<section id="mempanel" role="tabpanel" aria-labelledby="memoryTab" hidden></section>`,
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("Agents panel lacks %q", want)
		}
	}
	if strings.Count(panel, `role="tab"`) != 3 || strings.Count(panel, `role="tabpanel"`) != 3 {
		t.Error("expected three tabs and corresponding panels")
	}
	for _, want := range []string{
		`<span class="lbl">Agents</span>`, `el("span", "lbl", "Agents")`,
		"DeskMemory.createMemoryPanel(", "if (opening) memory.open();", "if (document.activeElement === frame) closePanel();",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}

// Reads use the desktop API. Human reviews use only two dedicated routes. Work starts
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
	if got := strings.Join(to, " | "); got != `API + "/ask" | "/memory-review/prepare" | "/memory-review/confirm" | API + "/search"` {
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
