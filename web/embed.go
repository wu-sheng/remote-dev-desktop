// Package web holds the desktop pages. The desktop page is embedded in desktop-server;
// the login page is served by HAProxy, so signing in works even when the server is down.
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
