// Package web holds the desktop pages. The desktop and code view pages are embedded in
// desktop-server; the login page is served by HAProxy, so signing in works even when the
// server is down.
package web

import (
	"bytes"
	_ "embed"
	"html"
	"strings"
)

//go:embed desktop.html
var desktopPage []byte

// DesktopScript is the desktop page's File Workspaces script: the workspace list grouped as
// aoe groups its sessions, the File Workspaces menu and the code panel. The page carries it
// inline, as its policy runs inline script only; testdata/ has its tests, which run under Node.
//
//go:embed desktop-workspaces.js
var DesktopScript []byte

// scriptMark is where the desktop page takes DesktopScript.
const scriptMark = "/*desktop-workspaces.js*/"

// SystemScript is the desktop page's System panel script: this machine's charts and top
// processes. The page carries it inline too, and testdata/ has its tests.
//
//go:embed desktop-system.js
var SystemScript []byte

// systemMark is where the desktop page takes SystemScript.
const systemMark = "/*desktop-system.js*/"

// SendBarScript is the desktop page's phone Send message bar: on phones, a large Send message
// button under the dashboard that presses its chat composer's own Send. The page carries it
// inline too; testdata/desktop-sendbar.test.js has its tests.
//
//go:embed desktop-sendbar.js
var SendBarScript []byte

// sendBarMark is where the desktop page takes SendBarScript.
const sendBarMark = "/*desktop-sendbar.js*/"

// DemosScript is the desktop page's Published Sites menu: the demos agents published, by
// project, AoE session and worktree, with Unpublish. The page carries it inline too;
// testdata/desktop-demos.test.js has its tests.
//
//go:embed desktop-demos.js
var DemosScript []byte

// demosMark is where the desktop page takes DemosScript.
const demosMark = "/*desktop-demos.js*/"

// ChannelsScript is the desktop page's Slack mode switch and web presence heartbeats. The page
// carries it inline too; testdata/desktop-channels.test.js has its tests.
//
//go:embed desktop-channels.js
var ChannelsScript []byte

// channelsMark is where the desktop page takes ChannelsScript.
const channelsMark = "/*desktop-channels.js*/"

// TransfersScript is the desktop page's Files menu and File Transfers panel: the Personal
// Inbox, the agents' upload and download requests, managed folders, uploads with progress and
// downloads of single files or one streamed ZIP. The page carries it inline too;
// testdata/desktop-transfers.test.js has its tests.
//
//go:embed desktop-transfers.js
var TransfersScript []byte

// transfersMark is where the desktop page takes TransfersScript.
const transfersMark = "/*desktop-transfers.js*/"

// TransfersCSS is the style of the Files menu and the File Transfers panel, inlined in the
// desktop page's style sheet.
//
//go:embed desktop-transfers.css
var TransfersCSS []byte

// transfersCSSMark is where the desktop page's style sheet takes TransfersCSS.
const transfersCSSMark = "/*desktop-transfers.css*/"

// MemoryScript is the desktop page's Memory view: the approved shared memory with its sources,
// read-only questions to an agent, and work started as an aoe session. The page carries it
// inline too; testdata/desktop-memory.test.js has its tests.
//
//go:embed desktop-memory.js
var MemoryScript []byte

// memoryMark is where the desktop page takes MemoryScript.
const memoryMark = "/*desktop-memory.js*/"

// MemoryCSS is the style of the Memory view, inlined in the desktop page's style sheet.
//
//go:embed desktop-memory.css
var MemoryCSS []byte

// memoryCSSMark is where the desktop page's style sheet takes MemoryCSS.
const memoryCSSMark = "/*desktop-memory.css*/"

//go:embed desktop-tokens.js
var tokensScript []byte

//go:embed desktop-tokens.css
var tokensCSS []byte

// Desktop is the desktop frame page with its menu and phone controls.
var Desktop = []byte(strings.NewReplacer(
	scriptMark, string(DesktopScript),
	"/*desktop-tokens.js*/", string(tokensScript),
	"/*desktop-tokens.css*/", string(tokensCSS),
	systemMark, string(SystemScript),
	sendBarMark, string(SendBarScript),
	demosMark, string(DemosScript),
	channelsMark, string(ChannelsScript),
	transfersMark, string(TransfersScript),
	transfersCSSMark, string(TransfersCSS),
	memoryMark, string(MemoryScript),
	memoryCSSMark, string(MemoryCSS),
).Replace(string(desktopPage)))

// Login is the sign-in page HAProxy serves.
//
//go:embed login.html
var Login []byte

// CodeView is the code view page (/code-view/{id}); its script and style sheet are served
// beside it, from this server only, so the page runs no inline code.
//
//go:embed code-view.html
var CodeView []byte

// CodeViewJS is the code view page's script.
//
//go:embed code-view.js
var CodeViewJS []byte

// CodeViewCSS is the code view page's style sheet.
//
//go:embed code-view.css
var CodeViewCSS []byte

// ownerMark is where a page names its owner: "<!--owner-->Remote Development Desktop".
const ownerMark = "<!--owner-->"

// Render names the owner in a page ("Sheng's Remote Development Desktop"); with no owner
// the page keeps its plain title. The name is escaped, so any text is safe.
func Render(page []byte, owner string) []byte {
	name := ""
	if owner = strings.TrimSpace(owner); owner != "" {
		name = html.EscapeString(owner + "'s ")
	}
	return bytes.ReplaceAll(page, []byte(ownerMark), []byte(name))
}
