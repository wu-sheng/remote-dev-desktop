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

// Desktop is the desktop frame page: the top bar and the dashboard in an iframe.
//
//go:embed desktop.html
var Desktop []byte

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
