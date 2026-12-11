// Package web holds the desktop pages. The desktop page is embedded in desktop-server;
// the login page is served by HAProxy, so signing in works even when the server is down.
package web

import _ "embed"

// Desktop is the desktop frame page: the top bar and the dashboard in an iframe.
//
//go:embed desktop.html
var Desktop []byte
