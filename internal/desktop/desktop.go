// Package desktop serves the desktop frame page (/desktop) from the platform.
package desktop

import (
	"context"
	"net/http"

	"github.com/wu-sheng/remote-dev-desktop/web"
)

// csp allows the page's inline script and style, calls to the platform API, the dashboard's
// web app manifest, and the dashboard (same origin) in its iframe; nothing may frame the page
// itself.
const csp = "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; " +
	"img-src 'self' data:; manifest-src 'self'; frame-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// Module serves the desktop page and the global Slack mode (channels.go).
type Module struct {
	page     []byte
	channels *Channels
}

// New returns the desktop page module; owner names whose desktop it is ("" for none), and
// channels keeps the Slack mode and web presence.
func New(owner string, channels *Channels) *Module {
	return &Module{page: web.Render(web.Desktop, owner), channels: channels}
}

// Name is the module name on the platform.
func (*Module) Name() string { return "desktop" }

// Register serves GET /desktop and the Slack mode calls.
func (m *Module) Register(mux *http.ServeMux) {
	m.channels.register(mux)
	registerBrowser(mux)
	mux.HandleFunc("GET /desktop", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Robots-Tag", "noindex")
		h.Set("Content-Security-Policy", csp)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(m.page)
	})
}

// Run keeps the Slack mode's state file fresh.
func (m *Module) Run(ctx context.Context) { m.channels.Run(ctx) }
