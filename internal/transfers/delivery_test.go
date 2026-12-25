package transfers

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/filegateway"
	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

func TestDeliveryThroughGateway(t *testing.T) {
	dir := socketDir(t)
	gateway, err := filegateway.New(filepath.Join(dir, "data"))
	must(t, err)
	socket := filepath.Join(dir, "g.sock")
	l, err := net.Listen("unix", socket)
	must(t, err)
	must(t, os.Chmod(socket, 0600))
	srv := &http.Server{Handler: gateway}
	go srv.Serve(l)
	defer srv.Close()
	c := NewClient(socket)
	p := &proxied{h: platform.New(New(Options{Socket: socket})).Handler()}
	const session = "0123456789abcdef"
	publish := func(names ...string) string {
		t.Helper()
		tr, err := c.Create(t.Context(), session, Create{Title: "Test", Kind: "download", Access: "download"})
		must(t, err)
		for _, name := range names {
			err = os.WriteFile(filepath.Join(tr.Directory, name), []byte("test"), 0600)
			must(t, err)
		}
		_, err = c.Complete(t.Context(), session, tr.ID)
		must(t, err)
		return WebPrefix + "/" + tr.ID
	}
	check := func(base string, want bool) {
		t.Helper()
		r := p.do(t, "GET", base+"/delivery", "")
		var v struct{ Served *bool }
		must(t, json.Unmarshal(r.Body.Bytes(), &v))
		if r.Code != 200 || v.Served == nil || *v.Served != want {
			t.Fatalf("expected served=%v, got %s", want, r.Body)
		}
	}
	base := publish("a b.txt", "c.txt")
	file := base + "/files/a%20b.txt"
	if p.do(t, "GET", base+"/delivery", "", "Origin", "https://other.example").Code != 403 {
		t.Fatal("cross-site receipt")
	}
	p.do(t, "GET", file, "", "Sec-Purpose", "prefetch;prerender")
	p.do(t, "GET", base+"/zip", "", "Purpose", "preview")
	p.do(t, "HEAD", file, "")
	p.do(t, "GET", base+"/files/missing", "")
	p.do(t, "GET", base+"/zip?name=c.txt", "")
	check(base, false)
	p.do(t, "GET", file, "", "Range", "bytes=2-3")
	p.do(t, "GET", file, "", "Range", "bytes=2-3")
	check(base, false)
	p.do(t, "GET", file, "", "Range", "bytes=0-1")
	check(base, true)
	if got := p.do(t, "GET", base, ""); !bytes.Contains(got.Body.Bytes(), []byte(`"status":"active"`)) {
		t.Fatal("GET changed transfer state")
	}
	if got := p.do(t, "POST", base+"/complete", "", desk...); got.Code != 200 {
		t.Fatal(got.Code)
	}
	if got := p.do(t, "GET", file, ""); got.Body.String() != "test" {
		t.Fatal("download lost after Done")
	}
	base = publish("a b.txt")
	check(base, false)
	p.do(t, "GET", base+"/files/a%20b.txt", "")
	check(base, true)
	base = publish("a", "b")
	p.do(t, "GET", base+"/zip", "")
	check(base, true)
	must(t, c.Cancel(t.Context(), session, base[len(WebPrefix)+1:]))
	check(base, false)
}

func TestDeliveryRequiresSuccessfulStream(t *testing.T) {
	var d deliveries
	tr := Transfer{ID: "0123456789abcdef0123456789abcdef", SessionID: "0123456789abcdef", Kind: "download", Files: []File{{Name: "file", Size: 4}}}
	req := httptest.NewRequest("GET", WebPrefix+"/"+tr.ID+"/files/file", nil)
	w := &streamWriter{ResponseWriter: httptest.NewRecorder()}
	w.Header().Set("Content-Length", "4")
	w.WriteHeader(http.StatusOK)
	rt := route{download: true, file: true}
	_, _ = w.Write([]byte("ab"))
	d.observe(req, w, rt)
	if d.served(tr) {
		t.Fatal("short file counted")
	}
	_, _ = w.Write([]byte("cd"))
	w.failed = true
	d.observe(req, w, rt)
	if d.served(tr) {
		t.Fatal("write error counted")
	}
	w.failed = false
	d.observe(req, w, rt)
	if !d.served(tr) {
		t.Fatal("complete file missed")
	}
	d.items[tr.ID].at = time.Now().Add(-2 * receiptTTL)
	if d.served(tr) {
		t.Fatal("expired receipt counted")
	}
}
