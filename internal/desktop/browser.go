package desktop

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/web"
)

const browserOrigin = "https://remotedev.ws"
const browserSocket = "/run/browser-usr-session.sock"

// Only forward the session cookie to our own TLS login proxy. This also protects
// browser control if another local account calls desktop-server directly.
func browserTransport(network, address string) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, address)
		},
		IdleConnTimeout: 30 * time.Second,
	}
}

func registerBrowser(mux *http.ServeMux) {
	verify := browserTransport("tcp", "127.0.0.1:443")
	control := browserTransport("unix", browserSocket)
	mux.HandleFunc("GET /desk-api/browser", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", strings.Replace(csp, "frame-ancestors 'none'", "frame-ancestors 'self'", 1))
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Write(web.Browser)
	})
	serve := browserControl(verify, control)
	mux.HandleFunc("POST /desk-api/browser/control", serve)
	mux.HandleFunc("POST /desk-api/browser/stream", serve)
}

func browserControl(verify, control http.RoundTripper) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Host != "remotedev.ws" || r.Header.Get("Origin") != browserOrigin || r.Header.Get("X-Desk-Request") != "1" ||
			r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		cookie, err := r.Cookie("aoe_sess")
		if err != nil || cookie.Value == "" {
			http.Error(w, "Sign in", 401)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
		defer cancel()
		check, _ := http.NewRequestWithContext(ctx, "GET", browserOrigin+"/desk-api/healthz", nil)
		check.AddCookie(cookie)
		resp, err := verify.RoundTrip(check)
		if err != nil {
			http.Error(w, "Desktop unavailable", 503)
			return
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if resp.StatusCode != 200 {
			if resp.StatusCode == 401 {
				http.Error(w, "Sign in", 401)
			} else {
				http.Error(w, "Login unavailable", 503)
			}
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
		if err != nil {
			http.Error(w, "Invalid request", 400)
			return
		}
		endpoint := "/desktop"
		if r.URL.Path == "/desk-api/browser/stream" {
			endpoint = "/stream"
		}
		req, _ := http.NewRequestWithContext(ctx, "POST", "http://localhost"+endpoint, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		out, err := control.RoundTrip(req)
		if err != nil {
			http.Error(w, "Browser unavailable", 503)
			return
		}
		defer out.Body.Close()
		if endpoint == "/stream" && out.Header.Get("Content-Type") == "application/octet-stream" {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(out.StatusCode)
			rc := http.NewResponseController(w)
			buf := make([]byte, 64<<10)
			for {
				n, err := out.Body.Read(buf)
				if n > 0 {
					if _, writeErr := w.Write(buf[:n]); writeErr != nil || rc.Flush() != nil {
						return
					}
				}
				if err != nil {
					return
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(out.StatusCode)
		io.Copy(w, io.LimitReader(out.Body, 8<<20))
	}
}
