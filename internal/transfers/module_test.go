package transfers

import (
	"bufio"
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

const tid = "0123456789abcdef0123456789abcdef"

type proxied struct {
	f   *fakeFiles
	h   http.Handler
	log *bytes.Buffer
}

func newProxy(t *testing.T) *proxied {
	f := newFiles(t)
	var buf bytes.Buffer
	m := New(Options{Socket: f.sock, Logger: slog.New(slog.NewTextHandler(&buf, nil))})
	return &proxied{f: f, h: platform.New(m).Handler(), log: &buf}
}

// do sends a raw request line, as a browser or an attacker could, to the platform's handler.
func (p *proxied) do(t *testing.T, method, target string, body string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	raw := method + " " + target + " HTTP/1.1\r\nHost: remotedev.ws\r\n"
	for i := 0; i+1 < len(hdr); i += 2 {
		raw += hdr[i] + ": " + hdr[i+1] + "\r\n"
	}
	if body != "" {
		raw += "Content-Length: " + itoa(len(body)) + "\r\n"
	}
	raw += "\r\n" + body
	r, err := http.ReadRequest(bufio.NewReader(strings.NewReader(raw)))
	if err != nil {
		return &httptest.ResponseRecorder{Code: 400}
	}
	r.RemoteAddr = "127.0.0.1:5555"
	rec := httptest.NewRecorder()
	p.h.ServeHTTP(rec, r)
	return rec
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}

var desk = []string{"Origin", "https://remotedev.ws", CSRFHeader, "1", "Sec-Fetch-Site", "same-origin"}

func TestProxyForwardsTheAPIsRoutes(t *testing.T) {
	p := newProxy(t)
	for _, tc := range []struct {
		method, target, body, wantPath, wantQuery string
	}{
		{"GET", WebPrefix, "", WebPrefix, ""},
		{"POST", WebPrefix, `{"title":"x","kind":"upload","access":"upload"}`, WebPrefix, ""},
		{"GET", WebPrefix + "/" + tid, "", WebPrefix + "/" + tid, ""},
		{"DELETE", WebPrefix + "/" + tid, "", WebPrefix + "/" + tid, ""},
		{"PUT", WebPrefix + "/" + tid + "/files/my%20file%20(1).txt", "raw bytes", WebPrefix + "/" + tid + "/files/my%20file%20(1).txt", ""},
		{"PUT", WebPrefix + "/" + tid + "/files/r%c3%a9sum%C3%A9%2Bx.pdf", "x", WebPrefix + "/" + tid + "/files/r%C3%A9sum%C3%A9%2Bx.pdf", ""},
		{"GET", WebPrefix + "/" + tid + "/files/a.txt", "", WebPrefix + "/" + tid + "/files/a.txt", ""},
		{"DELETE", WebPrefix + "/" + tid + "/files/a.txt", "", WebPrefix + "/" + tid + "/files/a.txt", ""},
		{"GET", WebPrefix + "/" + tid + "/zip", "", WebPrefix + "/" + tid + "/zip", ""},
		{"GET", WebPrefix + "/" + tid + "/zip?name=a.txt&name=b%20c.txt", "", WebPrefix + "/" + tid + "/zip", "name=a.txt&name=b%20c.txt"},
		{"GET", WebPrefix + "/" + tid + "/zip?name=sheng%27s.txt&name=sheng's%20b.txt", "", WebPrefix + "/" + tid + "/zip", "name=sheng's.txt&name=sheng's%20b.txt"},
		{"POST", WebPrefix + "/" + tid + "/complete", "", WebPrefix + "/" + tid + "/complete", ""},
		{"POST", WebPrefix + "/" + tid + "/unmount", "", WebPrefix + "/" + tid + "/unmount", ""},
		{"POST", WebPrefix + "/" + tid + "/mount", "", WebPrefix + "/" + tid + "/mount", ""},
	} {
		n := len(p.f.seen())
		hdr := append([]string{"Cookie", "aoe_sess=secret", "Authorization", "Bearer tok", SessionHeader, sessLive,
			"X-Forwarded-For", "1.2.3.4", "Forwarded", "for=1.2.3.4", "X-Real-Ip", "1.2.3.4", "X-Demo-Session", sessLive,
			"X-Verified", "1", "Content-Type", "application/json"}, desk...)
		rec := p.do(t, tc.method, tc.target, tc.body, hdr...)
		c := p.f.seen()
		if rec.Code != http.StatusOK || len(c) != n+1 {
			t.Errorf("%s %s = %d %s", tc.method, tc.target, rec.Code, rec.Body)
			continue
		}
		got := c[n]
		if got.Method != tc.method || got.RawPath != tc.wantPath || got.Query != tc.wantQuery || string(got.Body) != tc.body {
			t.Errorf("%s %s forwarded as %s %s ? %s body %q", tc.method, tc.target, got.Method, got.RawPath, got.Query, got.Body)
		}
		for k := range got.Header {
			switch k {
			case "Content-Type", "Content-Length", "Accept", "Accept-Encoding", "User-Agent", "Connection", CSRFHeader, "Origin":
			default:
				t.Errorf("%s %s forwarded header %s", tc.method, tc.target, k)
			}
		}
		if tc.method == "GET" && got.Header.Get(CSRFHeader) != "" {
			t.Errorf("GET forwarded %s", CSRFHeader)
		}
	}
}

func TestProxyRefusesSmuggledPaths(t *testing.T) {
	p := newProxy(t)
	for _, target := range []string{
		WebPrefix + "/",
		WebPrefix + "//",
		WebPrefix + "/" + tid + "/",
		WebPrefix + "/" + tid + "//zip",
		WebPrefix + "/" + strings.ToUpper(tid),
		WebPrefix + "/" + tid[:31],
		WebPrefix + "/" + tid + "x",
		WebPrefix + "/%30123456789abcdef0123456789abcdef",
		WebPrefix + "/" + tid + "/files/a%2Fb",
		WebPrefix + "/" + tid + "/files/a%2fb",
		WebPrefix + "/" + tid + "/files/a%5Cb",
		WebPrefix + "/" + tid + "/files/%2e%2e",
		WebPrefix + "/" + tid + "/files/%2E",
		WebPrefix + "/" + tid + "/files/..",
		WebPrefix + "/" + tid + "/files/a%00b",
		WebPrefix + "/" + tid + "/files/a%0d%0aX-File-Session:%20x",
		WebPrefix + "/" + tid + "/files/%E2%80%AEtxt.exe",
		WebPrefix + "/" + tid + "/files/%ff",
		WebPrefix + "/" + tid + "/files/.git",
		WebPrefix + "/" + tid + "/files/a/b",
		WebPrefix + "/" + tid + "/files",
		WebPrefix + "/" + tid + "/files/a.txt?x=1",
		WebPrefix + "/" + tid + "/files/a.txt?",
		WebPrefix + "/" + tid + "/files/a.txt;x",
		WebPrefix + "/" + tid + "/files/a+b.txt",
		WebPrefix + "/" + tid + "/files/a%41.txt",
		WebPrefix + "/" + tid + "/zip?name=a+b",
		WebPrefix + "/" + tid + "/zip?name=sheng%27s+b.txt",
		WebPrefix + "/" + tid + "/zip?name=../x",
		WebPrefix + "/" + tid + "/zip?name=a%2Fb",
		WebPrefix + "/" + tid + "/zip?other=1",
		WebPrefix + "/" + tid + "/zip?name=a;name=b",
		WebPrefix + "/" + tid + "/zip?name",
		WebPrefix + "?session_id=" + sessLive,
		WebPrefix + "/" + tid + "?x",
		WebPrefix + "/../control/transfers",
		WebPrefix + "/%2e%2e/control/transfers",
		WebPrefix + "/" + tid + "/%2e%2e/%2e%2e/%2e%2e/control/transfers",
		WebPrefix + "%2F" + tid,
		WebPrefix + "/" + tid + "/control",
		WebPrefix + "/" + tid + "/files%2Fa.txt",
		"/desk-api/transfersx",
		"http://evil.example" + WebPrefix,
	} {
		for _, method := range []string{"GET", "PUT", "POST", "DELETE"} {
			rec := p.do(t, method, target, "", desk...)
			if rec.Code < 300 || rec.Code == http.StatusOK {
				t.Errorf("%s %s = %d", method, target, rec.Code)
			}
		}
	}
	var names []string
	for i := 0; i < maxZipNames+1; i++ {
		names = append(names, "name=f"+itoa(i))
	}
	if rec := p.do(t, "GET", WebPrefix+"/"+tid+"/zip?"+strings.Join(names, "&"), "", desk...); rec.Code != http.StatusBadRequest {
		t.Errorf("201 zip names = %d", rec.Code)
	}
	for _, mt := range [][2]string{{"PATCH", WebPrefix}, {"PUT", WebPrefix}, {"DELETE", WebPrefix}, {"POST", WebPrefix + "/" + tid},
		{"GET", WebPrefix + "/" + tid + "/complete"}, {"POST", WebPrefix + "/" + tid + "/zip"}, {"POST", WebPrefix + "/" + tid + "/files/a"}} {
		if rec := p.do(t, mt[0], mt[1], "", desk...); rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d", mt[0], mt[1], rec.Code)
		}
	}
	if c := p.f.seen(); len(c) != 0 {
		t.Fatalf("smuggled requests reached the service: %+v", c)
	}
}

func TestProxyChecksOrigin(t *testing.T) {
	p := newProxy(t)
	put := WebPrefix + "/" + tid + "/files/a.txt"
	for _, hdr := range [][]string{
		{},
		{"Origin", "https://remotedev.ws"},
		{CSRFHeader, "1"},
		{CSRFHeader, "1", "Origin", "https://evil.example"},
		{CSRFHeader, "1", "Origin", "https://x.demo.remotedev.ws"},
		{CSRFHeader, "1", "Origin", "http://remotedev.ws"},
		{CSRFHeader, "1", "Origin", "null"},
		{CSRFHeader, "true", "Origin", "https://remotedev.ws"},
		{CSRFHeader, "1", "Origin", "https://remotedev.ws", "Sec-Fetch-Site", "same-site"},
	} {
		for _, mt := range [][2]string{{"PUT", put}, {"POST", WebPrefix + "/" + tid + "/complete"}, {"DELETE", WebPrefix + "/" + tid}} {
			if rec := p.do(t, mt[0], mt[1], "", hdr...); rec.Code != http.StatusForbidden {
				t.Errorf("%s %v = %d", mt[0], hdr, rec.Code)
			}
		}
	}
	for _, hdr := range [][]string{
		{"Sec-Fetch-Site", "cross-site"},
		{"Sec-Fetch-Site", "same-site"}, // a demo's subdomain
		{"Origin", "https://abc.demo.remotedev.ws"},
	} {
		if rec := p.do(t, "GET", put, "", hdr...); rec.Code != http.StatusForbidden {
			t.Errorf("GET %v = %d", hdr, rec.Code)
		}
	}
	if rec := p.do(t, "POST", WebPrefix, `{}`, append([]string{"Content-Type", "text/plain"}, desk...)...); rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("POST text/plain = %d", rec.Code)
	}
	if rec := p.do(t, "POST", WebPrefix, strings.Repeat("x", maxJSONBody+1), append([]string{"Content-Type", "application/json"}, desk...)...); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("large POST = %d", rec.Code)
	}
	if rec := p.do(t, "GET", WebPrefix, "body", desk...); rec.Code != http.StatusBadRequest {
		t.Errorf("GET with a body = %d", rec.Code)
	}
	if c := p.f.seen(); len(c) != 0 {
		t.Fatalf("refused requests reached the service: %+v", c)
	}
	if rec := p.do(t, "GET", put, "", "Sec-Fetch-Site", "none"); rec.Code != http.StatusOK {
		t.Errorf("a typed-in download = %d", rec.Code)
	}
}

func TestProxyMakesFilesDownloads(t *testing.T) {
	p := newProxy(t)
	p.f.web = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "x=1")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Location", "https://evil.example/")
		if strings.Contains(r.URL.Path, "/files/") || strings.HasSuffix(r.URL.Path, "/zip") {
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Disposition", "inline")
			io.WriteString(w, "<script>alert(1)</script>")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `{"transfers":[]}`)
	}
	for _, target := range []string{WebPrefix + "/" + tid + "/files/a.html", WebPrefix + "/" + tid + "/zip"} {
		rec := p.do(t, "GET", target, "", desk...)
		h := rec.Header()
		if rec.Code != 200 || h.Get("Set-Cookie") != "" || h.Get("Access-Control-Allow-Origin") != "" || h.Get("Location") != "" ||
			!strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || h.Get("Content-Type") != "application/octet-stream" ||
			h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("%s: %d %v", target, rec.Code, h)
		}
	}
	rec := p.do(t, "GET", WebPrefix, "", desk...)
	if rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Set-Cookie") != "" {
		t.Errorf("list: %v", rec.Header())
	}
}

func TestProxyOfflineAndFailuresLogNoNames(t *testing.T) {
	p := newProxy(t)
	p.f.web = func(w http.ResponseWriter, r *http.Request) {
		hj, _ := w.(http.Hijacker)
		c, _, _ := hj.Hijack()
		c.Close()
	}
	rec := p.do(t, "GET", WebPrefix+"/"+tid+"/files/tax-return-2026.pdf", "", desk...)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("broken service = %d", rec.Code)
	}
	var buf bytes.Buffer
	m := New(Options{Socket: filepath.Join(socketDir(t), "files.sock"), Logger: slog.New(slog.NewTextHandler(&buf, nil))})
	h := platform.New(m).Handler()
	r := httptest.NewRequest("GET", WebPrefix+"/"+tid+"/zip?name=tax-return-2026.pdf", nil)
	r.Host = "remotedev.ws"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "not running") {
		t.Errorf("offline = %d %s", w.Code, w.Body)
	}
	for _, l := range []string{p.log.String(), buf.String()} {
		if strings.Contains(l, "tax-return") || strings.Contains(l, tid) {
			t.Errorf("log names a file or transfer: %s", l)
		}
	}
}

func TestEscapeComponentMatchesEncodeURIComponent(t *testing.T) {
	for in, want := range map[string]string{
		"a b.txt": "a%20b.txt", "x+y&z=1": "x%2By%26z%3D1", "(1)!~*'": "(1)!~*'", "é": "%C3%A9", "a/b": "a%2Fb", "%": "%25",
	} {
		if got := escapeComponent(in); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
}
