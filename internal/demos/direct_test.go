package demos

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wu-sheng/remote-dev-desktop/internal/demogateway"
)

// oneApp is a machine with one app of this user's listening on 127.0.0.1, on any port.
type oneApp struct{}

func (oneApp) Listeners(int) ([]demogateway.Socket, error) {
	return []demogateway.Socket{{Addr: netip.MustParseAddr("127.0.0.1"), UID: uint32(os.Getuid()), Inode: 7}}, nil
}
func (oneApp) Program(uint64) (string, error) { return "node", nil }
func (a oneApp) Accepted(port int, _ netip.AddrPort) ([]demogateway.Socket, demogateway.Socket, bool, error) {
	ls, _ := a.Listeners(port)
	return ls, ls[0], true, nil
}

// TestDirectLinkOpensThroughTheSignIn runs the gateway as it is, behind its control socket.
// The direct link made from its /demo/<name>/<id> link is the host it serves the demo on, with
// the site's custom port kept. Opened without a demo session, the link goes to that /demo/
// entry, which only HAProxy's sign-in lets through and which still brings the browser back to
// the direct link with a session: the desktop's sign-in first, then the app's own.
func TestDirectLinkOpensThroughTheSignIn(t *testing.T) {
	for _, site := range []string{"https://remotedev.ws", "https://desk.example:8443"} {
		gw, err := demogateway.New(demogateway.Options{Site: site, Prober: oneApp{}})
		must(t, err)
		sock := filepath.Join(socketDir(t), "demo.sock")
		l, err := net.Listen("unix", sock)
		must(t, err)
		srv := &http.Server{Handler: gw.ControlHandler()}
		go srv.Serve(l)
		t.Cleanup(func() { srv.Close() })

		d, err := NewClient(sock).Publish(context.Background(), PublishRequest{Name: "app", Port: 3000, Session: sessLive, Root: "/abs/tree"})
		must(t, err)
		entry := site + "/demo/app/" + d.ID
		link, ok := directURL(d.URL, site, d.Name, d.ID)
		if d.URL != entry || !ok || link != "https://"+d.ID+".demo."+strings.TrimPrefix(site, "https://")+"/" {
			t.Fatalf("%s: gateway link %q, direct %q %v", site, d.URL, link, ok)
		}

		get := func(u string, h ...string) *httptest.ResponseRecorder {
			r := httptest.NewRequest("GET", u, nil)
			r.Header.Set("Sec-Fetch-Mode", "navigate")
			r.Header.Set("Sec-Fetch-Dest", "document")
			r.Header.Set("Sec-Fetch-Site", "same-site") // a link on the desktop
			for i := 0; i+1 < len(h); i += 2 {
				r.Header.Set(h[i], h[i+1])
			}
			rec := httptest.NewRecorder()
			gw.PublicHandler().ServeHTTP(rec, r)
			return rec
		}
		if rec := get(link); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != entry {
			t.Errorf("%s: the direct link without a session = %d %q, want the signed-in entry %s", site, rec.Code, rec.Header().Get("Location"), entry)
		}
		if rec := get(entry); rec.Code != http.StatusForbidden {
			t.Errorf("%s: the entry without the desktop's sign-in = %d", site, rec.Code)
		}
		rec := get(entry, demogateway.VerifiedHeader, "1")
		exchange := strings.TrimSuffix(link, "/") + demogateway.ExchangePath + "?grant="
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, exchange) {
			t.Fatalf("%s: the signed-in entry = %d %q, want the direct host's exchange", site, rec.Code, loc)
		}
		if rec := get(loc, "Sec-Fetch-Site", "cross-site"); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != link ||
			!strings.HasPrefix(rec.Header().Get("Set-Cookie"), demogateway.CookieName+"=") {
			t.Errorf("%s: the exchange = %d %q %q, want a session and the direct link", site, rec.Code, rec.Header().Get("Location"), rec.Header().Get("Set-Cookie"))
		}
	}
}
