package web

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

// The File Transfers script and style are inlined in the desktop page, each exactly once, in
// the element its mark sits in, and nothing in them closes that element early.
func TestDesktopCarriesFileTransfers(t *testing.T) {
	page := string(Desktop)
	for _, mark := range []string{transfersMark, transfersCSSMark} {
		if strings.Contains(page, mark) {
			t.Errorf("the desktop page still has the mark %s", mark)
		}
		if strings.Count(string(desktopPage), mark) != 1 {
			t.Errorf("desktop.html has %d marks %s, want 1", strings.Count(string(desktopPage), mark), mark)
		}
	}
	if len(TransfersScript) == 0 || len(TransfersCSS) == 0 {
		t.Fatal("the File Transfers script or style is empty")
	}
	if strings.Count(page, string(TransfersScript)) != 1 {
		t.Error("the desktop page does not carry desktop-transfers.js once")
	}
	if strings.Count(page, string(TransfersCSS)) != 1 {
		t.Error("the desktop page does not carry desktop-transfers.css once")
	}
	// The script sits in a <script> of its own, after the scripts it does not need and before
	// the page's own script, which uses window.DeskTransfers.
	if !strings.Contains(string(desktopPage), "<script>"+transfersMark+"</script>") {
		t.Error("desktop-transfers.js is not in a <script> element of its own")
	}
	js := strings.Index(page, string(TransfersScript))
	if use := strings.Index(page, "T = window.DeskTransfers"); use < js {
		t.Error("the page uses DeskTransfers before the script that defines it")
	}
	// The style is inside the page's one <style>, after the rules it builds on (.btn, #features).
	css := strings.Index(page, string(TransfersCSS))
	open, end := strings.Index(page, "<style>"), strings.Index(page, "</style>")
	if open < 0 || css < open || css > end {
		t.Error("desktop-transfers.css is not inside the page's <style>")
	}
	if btn := strings.Index(page, ".btn{display:inline-flex"); btn < 0 || btn > css {
		t.Error("desktop-transfers.css comes before the .btn rule it overrides")
	}
	low := strings.ToLower(string(TransfersScript))
	for _, bad := range []string{"</script", "<!--", ownerMark} {
		if strings.Contains(low, bad) {
			t.Errorf("desktop-transfers.js has %q, which would break the page around it", bad)
		}
	}
	lowCSS := strings.ToLower(string(TransfersCSS))
	for _, bad := range []string{"</style", "<!--", ownerMark, "@import", "url("} {
		if strings.Contains(lowCSS, bad) {
			t.Errorf("desktop-transfers.css has %q", bad)
		}
	}
	// The owner's name is still filled in on a page that carries them.
	if got := string(Render(Desktop, "Sheng")); !strings.Contains(got, "Sheng&#39;s Remote") || !strings.Contains(got, string(TransfersScript)) {
		t.Error("rendering the page with an owner lost the owner or the File Transfers script")
	}
}

// The top bar has Files (a menu of File Workspaces and File Transfers) on wide screens, and
// File Workspaces and File Transfers themselves in Menu on phones. Each is a dropdown button
// with its dialog.
func TestDesktopHasFilesAndFileTransfers(t *testing.T) {
	page := string(desktopPage)
	nav := regexp.MustCompile(`(?s)<nav id="features"[^>]*>.*?</nav>`).FindString(page)
	if nav == "" {
		t.Fatal("no top bar tools")
	}
	ids := regexp.MustCompile(`<button [^>]*id="(\w+)"`).FindAllStringSubmatch(nav, -1)
	var order []string
	for _, m := range ids {
		order = append(order, m[1])
	}
	if got, want := strings.Join(order, " "), "usage filesBtn codeBtn xferBtn sysBtn demoBtn"; got != want {
		t.Errorf("the top bar's tools are %q, want %q", got, want)
	}
	for id, attrs := range map[string][]string{
		"filesBtn": {`aria-controls="filesmenu"`, `aria-label="Files"`},
		"xferBtn":  {`aria-controls="xferpanel"`, `aria-label="File Transfers"`},
	} {
		btn := regexp.MustCompile(`<button [^>]*id="` + id + `"[^>]*>.*?</button>`).FindString(nav)
		for _, attr := range append(attrs, `type="button"`, `class="btn dropdown"`, `aria-haspopup="dialog"`, `aria-expanded="false"`,
			`<span class="fbadge" hidden aria-hidden="true"></span>`, `class="chev"`) {
			if !strings.Contains(btn, attr) {
				t.Errorf("the %s button lacks %s: %s", id, attr, btn)
			}
		}
	}
	for id, label := range map[string]string{"filesmenu": "filesTitle", "xferpanel": "xferTitle"} {
		div := regexp.MustCompile(`<div id="` + id + `"[^>]*></div>`).FindString(page)
		for _, attr := range []string{`role="dialog"`, `aria-labelledby="` + label + `"`, `tabindex="-1"`} {
			if !strings.Contains(div, attr) {
				t.Errorf("#%s lacks %s: %s", id, attr, div)
			}
		}
	}
	// The script names the dialogs' titles the markup points at.
	for _, id := range []string{`head.id = "filesTitle"`, `title.id = "xferTitle"`} {
		if !strings.Contains(string(TransfersScript), id) {
			t.Errorf("desktop-transfers.js lacks %s", id)
		}
	}
	// Wide: Files only. Phones: File Workspaces and File Transfers in Menu, no Files.
	css := string(TransfersCSS)
	if !strings.Contains(css, "#codeBtn,#xferBtn{display:none}") {
		t.Error("File Workspaces and File Transfers are not folded into Files on wide screens")
	}
	phone := regexp.MustCompile(`(?s)@media \(max-width:700px\)\{(.*)\}\s*$`).FindStringSubmatch(css)
	if phone == nil || !strings.Contains(phone[1], "#filesBtn{display:none}") || !strings.Contains(phone[1], "#codeBtn,#xferBtn{display:inline-flex}") {
		t.Error("on phones Menu does not hold File Workspaces and File Transfers instead of Files")
	}
	// The panels scroll inside themselves, never sideways, and show only while open.
	for _, want := range []string{"#filesmenu{position:fixed", "#xferpanel{position:fixed", "#filesmenu.open{display:block}", "#xferpanel.open{display:block}"} {
		if !strings.Contains(css, want) {
			t.Errorf("desktop-transfers.css lacks %q", want)
		}
	}
	rules := regexp.MustCompile(`#(filesmenu|xferpanel)\{position:fixed[^}]*\}`).FindAllString(css, -1)
	if len(rules) != 2 {
		t.Errorf("found %d File Transfers panel rules, want 2", len(rules))
	}
	for _, rule := range rules {
		if !strings.Contains(rule, "overflow-x:hidden") || !strings.Contains(rule, "display:none") {
			t.Errorf("a File Transfers panel may scroll sideways or show while closed: %s", rule)
		}
	}
	// A hidden element in the panel stays hidden whatever its class sets.
	if !strings.Contains(css, "#xferpanel [hidden]{display:none!important}") {
		t.Error("hidden File Transfers controls can show")
	}
}

// A transfer link, /desktop?transfer=<id>, opens File Transfers at that transfer. The query
// leaves the address bar at once, and such a link is never sent to the plain dashboard of the
// home-screen app.
func TestDesktopOpensTransferLinks(t *testing.T) {
	page := string(desktopPage)
	link := strings.Index(page, "var wantTransfer = T.linkTarget(location.href, location.origin);")
	strip := strings.Index(page, `if (location.search) history.replaceState(history.state, "", location.pathname + location.hash);`)
	plain := strings.Index(page, `if (!wantTransfer && location.hash === "#/" && (navigator.standalone === true`)
	if link < 0 || strip < 0 || plain < 0 {
		t.Fatalf("the transfer link handling is missing: link %d, strip %d, standalone %d", link, strip, plain)
	}
	if !(link < strip && strip < plain) {
		t.Error("the page must read the transfer id, then clear the query, before it may leave for the plain dashboard")
	}
	for _, want := range []string{
		"if (wantTransfer) openTransfers(wantTransfer); else transfers.refresh();",
		"T.interceptTransferLinks(frame.contentDocument, location.origin, function (id) { openTransfers(id); })",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	// Opening adds one history entry marked with a token; Back closes the panel, and closing it
	// takes back only its own entry.
	for _, want := range []string{
		`history.pushState({ deskTransfers: xferToken }, "", location.pathname + location.hash)`,
		"ours = !!xferToken && !!history.state && history.state.deskTransfers === xferToken",
		"if (back) history.back();",
		`addEventListener("popstate", function (e) {`,
		"closeTransfers(false, true)",
		// The code panel closes first, with its own entry.
		"if (viewer.isOpen()) viewer.close().then(show); else show();",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	// The pushed URL keeps no query: a transfer id never reaches the dashboard's history.
	if regexp.MustCompile(`pushState\([^)]*location\.search`).MatchString(page) || regexp.MustCompile(`pushState\([^)]*transfer=`).MatchString(page) {
		t.Error("the panel's history entry carries a query")
	}
}

// Files and File Transfers close with the other menus and close them as they open; clicks,
// Escape and focus loss behave as for the other panels, and uploads are not lost by accident.
func TestDesktopFileTransfersInteractions(t *testing.T) {
	page := string(desktopPage)
	// Every other opener closes both.
	openers := map[string]string{
		"usage":     "closeMenu(); closeCode(); closeSystem(); closeDemos(); closeConn(); closeProfile(); closeFiles(); closeTransfers();",
		"menu":      "closePanel(); closeCode(); closeSystem(); closeDemos(); closeConn(); closeProfile(); closeFiles(); closeTransfers();",
		"pop":       "closeMenu(); closePanel(); closeCode(); closeSystem(); closeDemos(); closeFiles(); closeTransfers();",
		"code view": "closePanel(); closeCode(); closeMenu(); closeSystem(); closeDemos(); closeFiles(); closeTransfers();",
		"workspace": "closeMenu(); closePanel(); closeSystem(); closeDemos(); closeConn(); closeProfile(); closeFiles(); closeTransfers();",
		"system":    "closeMenu(); closePanel(); closeCode(); closeDemos(); closeConn(); closeProfile(); closeFiles(); closeTransfers();",
		"demos":     "closeMenu(); closePanel(); closeCode(); closeSystem(); closeConn(); closeProfile(); closeFiles(); closeTransfers();",
		"files":     "closeMenu(); closePanel(); closeCode(); closeSystem(); closeDemos(); closeConn(); closeProfile(); closeTransfers();",
		"transfers": "closeMenu(); closePanel(); closeCode(); closeSystem(); closeDemos(); closeConn(); closeProfile(); closeFiles();",
	}
	for name, want := range openers {
		if !strings.Contains(page, want) {
			t.Errorf("the %s opener lacks %q", name, want)
		}
	}
	for _, want := range []string{
		// A click outside closes them; a click on a control the panel just re-rendered does not.
		"if (!filesMenu.contains(e.target)) closeFiles();",
		"if (!xferPanel.contains(e.target) && e.target.isConnected !== false) closeTransfers();",
		// Escape closes them and counts as handled.
		`filesMenu.classList.contains("open") || xferPanel.classList.contains("open")`,
		"closeFiles(true); closeTransfers(true);",
		// The window losing focus closes Files; File Transfers only for a click in the dashboard,
		// since a file picker takes the focus while it is open.
		"if (document.activeElement === frame) closeTransfers();",
		// Leaving the page with uploads going asks first.
		`addEventListener("beforeunload", function (e) { if (transfers.uploading()) { e.preventDefault(); e.returnValue = ""; } });`,
		// Polls pause while the page is hidden.
		`if (document.visibilityState === "hidden") return;`,
		// The counts on Files and File Transfers come from the panel's reads.
		"onSummary: showTransferCounts", "signedOut: signedOut",
		"placeUnder(filesMenu, filesBtn, 420)", "placeCode(); placeDemos(); placeFiles();",
		"shown(codeBtn) ? codeBtn : shown(filesBtn) ? filesBtn : menuToggle",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	blur := regexp.MustCompile(`(?s)window\.addEventListener\("blur", function \(\) \{\n\s*([^\n]*)`).FindStringSubmatch(page)
	if blur == nil || !strings.Contains(blur[1], "closeFiles();") || strings.Contains(blur[1], "closeTransfers();") {
		t.Errorf("on blur Files must close at once and File Transfers must not: %v", blur)
	}
	// The page sends nothing to the transfers API itself: the panel's script does, with the
	// CSRF header, and the page never names the file gateway's socket or private routes.
	script := page[strings.Index(page, "<script>\n(function () {"):]
	for _, bad := range []string{`fetch("/desk-api/transfers`, `"/desk-api/transfers/`, "X-File-Session", "/control/", "files.sock", "innerHTML"} {
		if strings.Contains(script, bad) {
			t.Errorf("the page's own script has %q", bad)
		}
	}
	js := string(TransfersScript)
	for _, want := range []string{`var BASE = "/desk-api/transfers";`, `var CSRF_HEADER = "X-Desk-Request";`, `credentials: "same-origin"`,
		`x.setRequestHeader(CSRF_HEADER, "1")`} {
		if !strings.Contains(js, want) {
			t.Errorf("desktop-transfers.js lacks %q", want)
		}
	}
	for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "window.confirm", "localStorage", "sessionStorage", "X-File-Session"} {
		if strings.Contains(js, bad) {
			t.Errorf("desktop-transfers.js has %q", bad)
		}
	}
}

// The new marks are unique, and no mark appears inside a script it would be replaced in.
func TestDesktopMarksAreDistinct(t *testing.T) {
	marks := []string{scriptMark, systemMark, sendBarMark, demosMark, channelsMark, transfersMark, transfersCSSMark}
	seen := map[string]bool{}
	for _, m := range marks {
		if seen[m] {
			t.Errorf("mark %s is used twice", m)
		}
		seen[m] = true
	}
	for name, src := range map[string][]byte{"desktop-workspaces.js": DesktopScript, "desktop-system.js": SystemScript, "desktop-sendbar.js": SendBarScript,
		"desktop-demos.js": DemosScript, "desktop-channels.js": ChannelsScript, "desktop-transfers.js": TransfersScript, "desktop-transfers.css": TransfersCSS} {
		for _, m := range marks {
			if bytes.Contains(src, []byte(m)) {
				t.Errorf("%s holds the mark %s", name, m)
			}
		}
	}
}
