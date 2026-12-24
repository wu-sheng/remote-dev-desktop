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
// the last-hour filter, aoe's grouping, the File Workspaces menu, the code panel, the System
// panel, the Files menu and File Transfers panel, the Memory view, and what the pages do across
// windows, on fixtures and a fake DOM; nothing is fetched. Without Node the test is skipped,
// except in CI, where it has to run.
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
	if bytes.Contains(Desktop, []byte(systemMark)) || !bytes.Contains(Desktop, SystemScript) {
		t.Fatal("the desktop page does not carry its System script inline")
	}
	// The scripts are inlined in <script> elements of a page whose owner's name is filled in.
	if bytes.Contains(Desktop, []byte(channelsMark)) || !bytes.Contains(Desktop, ChannelsScript) {
		t.Fatal("the desktop page does not carry its Slack mode script inline")
	}
	if bytes.Contains(Desktop, []byte(demosMark)) || !bytes.Contains(Desktop, DemosScript) {
		t.Fatal("the desktop page does not carry its Published Sites script inline")
	}
	if bytes.Contains(Desktop, []byte(transfersMark)) || !bytes.Contains(Desktop, TransfersScript) {
		t.Fatal("the desktop page does not carry its File Transfers script inline")
	}
	if bytes.Contains(Desktop, []byte(transfersCSSMark)) || !bytes.Contains(Desktop, TransfersCSS) {
		t.Fatal("the desktop page does not carry its File Transfers style inline")
	}
	if bytes.Contains(Desktop, []byte(memoryMark)) || !bytes.Contains(Desktop, MemoryScript) {
		t.Fatal("the desktop page does not carry its Memory script inline")
	}
	if bytes.Contains(Desktop, []byte(memoryCSSMark)) || !bytes.Contains(Desktop, MemoryCSS) {
		t.Fatal("the desktop page does not carry its Memory style inline")
	}
	for name, script := range map[string][]byte{"desktop-workspaces.js": DesktopScript, "desktop-system.js": SystemScript,
		"desktop-demos.js": DemosScript, "desktop-channels.js": ChannelsScript, "desktop-transfers.js": TransfersScript,
		"desktop-memory.js": MemoryScript} {
		low := strings.ToLower(string(script))
		for _, bad := range []string{"</script", "<!--", ownerMark} {
			if strings.Contains(low, bad) {
				t.Errorf("%s has %q, which would break the page around it", name, bad)
			}
		}
	}
}

// System is a dropdown of the top bar's tools, beside File Workspaces, that opens a dialog;
// the page closes it with the other menus and pauses it while hidden.
func TestDesktopHasSystem(t *testing.T) {
	page := string(desktopPage)
	nav := regexp.MustCompile(`(?s)<nav id="features"[^>]*>.*?</nav>`).FindString(page)
	btn := regexp.MustCompile(`<button [^>]*id="sysBtn"[^>]*>`).FindString(nav)
	if btn == "" {
		t.Fatal("System is not among the top bar's tools")
	}
	for _, attr := range []string{`aria-haspopup="dialog"`, `aria-expanded="false"`, `aria-controls="syspanel"`, `type="button"`} {
		if !strings.Contains(btn, attr) {
			t.Errorf("the System button lacks %s: %s", attr, btn)
		}
	}
	if strings.Index(nav, `id="codeBtn"`) > strings.Index(nav, `id="sysBtn"`) {
		t.Error("System comes before File Workspaces")
	}
	panel := regexp.MustCompile(`<div id="syspanel"[^>]*>`).FindString(page)
	for _, attr := range []string{`role="dialog"`, `aria-labelledby="sysTitle"`, `tabindex="-1"`} {
		if !strings.Contains(panel, attr) {
			t.Errorf("the System panel lacks %s: %s", attr, panel)
		}
	}
	for _, want := range []string{
		"DeskSystem.createSystemPanel(", `addEventListener("visibilitychange"`, "system.visibility()",
		"closeSystem(true)", "if (!sysPanel.contains(e.target)) closeSystem();", "if (document.activeElement === frame) closeSystem();",
		"#syspanel{position:fixed", "overflow-x:hidden", ".sysgrid{display:grid;grid-template-columns:minmax(0,1fr)",
		"@media (min-width:760px){.sysgrid{grid-template-columns:repeat(2,minmax(0,1fr))",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	// Each of the other menus closes System as it opens.
	for _, opener := range []string{"closeMenu(); closeCode(); closeSystem();", "closePanel(); closeCode(); closeSystem();",
		"closeMenu(); closePanel(); closeSystem();", "closePanel(); closeCode(); closeMenu(); closeSystem();"} {
		if !strings.Contains(page, opener) {
			t.Errorf("the page lacks %q", opener)
		}
	}
}

// Published Sites is the last of the top bar's tools, after System (in Menu on phones), a
// dropdown that opens a dialog placed like File Workspaces. It closes with the other menus, and
// each of them closes it. Unpublishing is a DELETE with the desktop's CSRF header, and the page
// publishes nothing.
func TestDesktopHasPublishedDemos(t *testing.T) {
	page := string(desktopPage)
	nav := regexp.MustCompile(`(?s)<nav id="features"[^>]*>.*?</nav>`).FindString(page)
	btn := regexp.MustCompile(`<button [^>]*id="demoBtn"[^>]*>.*?</button>`).FindString(nav)
	if btn == "" {
		t.Fatal("Published Sites is not among the top bar's tools")
	}
	for _, attr := range []string{`aria-haspopup="dialog"`, `aria-expanded="false"`, `aria-controls="demopanel"`, `type="button"`,
		`class="btn dropdown"`, `<span class="label-wide">Published Sites</span>`, `<span class="label-short">Sites</span>`, `class="chev"`} {
		if !strings.Contains(btn, attr) {
			t.Errorf("the Published Sites button lacks %s: %s", attr, btn)
		}
	}
	if strings.Index(nav, `id="sysBtn"`) > strings.Index(nav, `id="demoBtn"`) || strings.LastIndex(nav, "<button") != strings.Index(nav, `<button class="btn dropdown" id="demoBtn"`) {
		t.Error("Published Sites is not the tool after System")
	}
	panel := regexp.MustCompile(`<div id="demopanel"[^>]*>`).FindString(page)
	for _, attr := range []string{`role="dialog"`, `aria-labelledby="demoTitle"`, `tabindex="-1"`} {
		if !strings.Contains(panel, attr) {
			t.Errorf("the Published Sites panel lacks %s: %s", attr, panel)
		}
	}
	for _, want := range []string{
		"<script>/*desktop-demos.js*/</script>", "DeskDemos.createDemoPanel(", "signedOut: signedOut",
		"placeUnder(demoPanel, demoAnchor(), 640)", "shown(demoBtn) ? demoBtn : menuToggle", "placeCode(); placeDemos();",
		"closeMenu(); closePanel(); closeCode(); closeSystem();", "if (!demoPanel.contains(e.target)) closeDemos();",
		"closeDemos(true);", "demoPanel.classList.contains(\"open\")", "if (document.activeElement === frame) closeDemos();",
		"placeCode(); placeDemos(); placeFiles();",
		"#demopanel{position:fixed", "#features .btn .label-wide{display:inline}",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	// Each of the other menus, and the code panel, closes Published Sites as it opens.
	for _, opener := range []string{"closeMenu(); closeCode(); closeSystem(); closeDemos();", "closePanel(); closeCode(); closeSystem(); closeDemos();",
		"closeMenu(); closePanel(); closeSystem(); closeDemos();", "closeMenu(); closePanel(); closeCode(); closeDemos();",
		"closePanel(); closeCode(); closeMenu(); closeSystem(); closeDemos();"} {
		if !strings.Contains(page, opener) {
			t.Errorf("the page lacks %q", opener)
		}
	}
	script := string(DemosScript)
	for _, want := range []string{`method: "DELETE"`, `headers: { "X-Desk-Request": "1" }`, `credentials: "same-origin"`, `a.target = "_blank"`,
		`a.rel = "noopener noreferrer"`} {
		if !strings.Contains(script, want) {
			t.Errorf("desktop-demos.js lacks %q", want)
		}
	}
	for _, bad := range []string{"POST", "innerHTML", "insertAdjacentHTML", "document.write", "eval(", "window.confirm"} {
		if strings.Contains(script, bad) {
			t.Errorf("desktop-demos.js has %q", bad)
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
	// On wide screens the Files menu holds File Workspaces (its own button shows on phones, in
	// Menu), and File Workspaces opens under whichever control is shown.
	if !strings.Contains(string(TransfersCSS), "#codeBtn,#xferBtn{display:none}") || !strings.Contains(string(TransfersScript), `ws.setAttribute("data-open", "workspaces")`) {
		t.Error("File Workspaces is not reached through Files on wide screens")
	}
	for _, want := range []string{"#codepanel{position:fixed", `id="safeArea"`, "W.placeMenu(", "interceptCodeLinks(", "followSession(",
		"workspaces: function (e) { closeFiles(); toggleCode(e); }", "shown(codeBtn) ? codeBtn : shown(filesBtn) ? filesBtn : menuToggle"} {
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

// The profile menu holds Slack mode and log out; the connection light stays its own header
// button, and the host and plan-limit time are in its panel, not the header.
func TestDesktopProfileAndConnectionMarkup(t *testing.T) {
	page := string(Desktop)
	part := func(start, end string) string {
		i := strings.Index(page, start)
		if i < 0 {
			t.Fatalf("no %q in the desktop page", start)
		}
		j := strings.Index(page[i:], end)
		if j < 0 {
			t.Fatalf("no %q after %q", end, start)
		}
		return page[i : i+j]
	}
	header := part("<header>", "</header>")
	profile := part(`<div id="profilepanel"`, `<div id="codepanel"`)
	conn := part(`<div id="connpanel"`, `<div id="profilepanel"`)
	for _, want := range []string{`id="slackMode"`, `id="logoutBtn" type="button" aria-haspopup="dialog"`} {
		if !strings.Contains(profile, want) {
			t.Errorf("the profile menu lacks %s", want)
		}
	}
	// Log out asks first: the menu has no direct /logout link, only the dialog's Log out goes there.
	if strings.Contains(page, `href="/logout"`) {
		t.Error("the desktop page links /logout directly, without the confirmation")
	}
	dlg := part(`<dialog id="logoutDlg"`, `</dialog>`)
	for _, want := range []string{`aria-labelledby="logoutTitle"`, `aria-describedby="logoutText"`, `>Log out?</h2>`,
		`this browser only`, `id="logoutCancel" type="button" autofocus>Cancel<`, `id="logoutConfirm" type="button">Log out<`} {
		if !strings.Contains(dlg, want) {
			t.Errorf("the log out dialog lacks %s", want)
		}
	}
	if strings.Index(dlg, `id="logoutCancel"`) > strings.Index(dlg, `id="logoutConfirm"`) {
		t.Error("Cancel must come before Log out")
	}
	if !strings.Contains(dlg, `>You’ll be signed out on this browser only.</p>`) {
		t.Error("the log out dialog text changed")
	}
	if !strings.Contains(page, `#logoutDlg .ldacts{display:flex;justify-content:space-between;`) {
		t.Error("Cancel and Log out must sit apart")
	}
	if strings.Contains(page, "LOGOUT_ARM_MS") || strings.Contains(page, "logoutAt") {
		t.Error("Log out must not ignore presses for a time after the dialog opens")
	}
	script := part(`var logoutDlg = document.getElementById("logoutDlg")`, `logoutDlg.addEventListener("close"`)
	for _, want := range []string{`logoutDlg.showModal()`, `logoutCancel.focus()`, `location.assign("/logout")`,
		`if (logoutConfirm.disabled) return;`, `logoutConfirm.disabled = true;`, `e.target === logoutDlg`, `e.stopPropagation()`} {
		if !strings.Contains(script, want) {
			t.Errorf("the log out confirmation script lacks %s", want)
		}
	}
	if strings.Count(page, `"/logout"`) != 1 {
		t.Error("only the dialog's Log out may navigate to /logout")
	}
	if !strings.Contains(header, `id="connBtn"`) || strings.Contains(profile, `id="connBtn"`) {
		t.Error("the connection light must be a header button outside the profile menu")
	}
	for _, id := range []string{`id="hostname"`, `id="upd"`} {
		if !strings.Contains(conn, id) || strings.Contains(header, id) {
			t.Errorf("%s belongs in the connection panel, not the header", id)
		}
	}
	if !regexp.MustCompile(`@media \(max-width:379px\),\(min-width:701px\) and \(max-width:796px\)\{\.brand b\{display:none\}\}`).MatchString(page) {
		t.Error("the brand is not icon-only at its tight widths")
	}
}
