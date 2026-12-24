package transfers

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/wu-sheng/remote-dev-desktop/internal/filegateway"
	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

func TestFileRangeThroughProxy(t *testing.T) {
	dir := socketDir(t)
	f, err := filegateway.New(filepath.Join(dir, "data"))
	must(t, err)
	path := filepath.Join(dir, "f.sock")
	l, err := net.Listen("unix", path)
	must(t, err)
	must(t, os.Chmod(path, 0600))
	srv := &http.Server{Handler: f}
	go srv.Serve(l)
	defer srv.Close()
	p := &proxied{h: platform.New(New(Options{Socket: path})).Handler()}
	rec := p.do(t, "POST", WebPrefix, `{"kind":"mount","access":"both","title":"Test"}`, append([]string{"Content-Type", "application/json"}, desk...)...)
	var transfer Transfer
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	must(t, json.Unmarshal(rec.Body.Bytes(), &transfer))
	data := bytes.Repeat([]byte("0123456789abcdef0"), 8)
	target := WebPrefix + "/" + transfer.ID + "/files/test.bin"
	must(t, os.WriteFile(filepath.Join(dir, "data", "inbox", transfer.ID, "test.bin"), data, 0600))
	head := p.do(t, "HEAD", target, "")
	tag := head.Header().Get("ETag")
	if head.Code != 200 || head.Header().Get("Content-Length") != strconv.Itoa(len(data)) || head.Body.Len() != 0 || head.Header().Get("Accept-Ranges") != "bytes" || tag == "" {
		t.Fatalf("invalid metadata: %d %v", head.Code, head.Header())
	}
	if r := p.do(t, "HEAD", target, "", "Origin", "https://elsewhere.example"); r.Code != 403 {
		t.Fatalf("cross-origin HEAD returned %d", r.Code)
	}
	part := p.do(t, "GET", target, "", "Range", "bytes=10-29", "If-Range", tag)
	if part.Code != 206 || !bytes.Equal(part.Body.Bytes(), data[10:30]) || part.Header().Get("ETag") != tag || part.Header().Get("Content-Range") != "bytes 10-29/136" {
		t.Fatalf("range: %d %v", part.Code, part.Header())
	}
	if r := p.do(t, "GET", target, "", "Range", "bytes=999-"); r.Code != 416 || r.Header().Get("Content-Range") != "bytes */136" {
		t.Fatalf("invalid range: %d %v", r.Code, r.Header())
	}
	if r := p.do(t, "GET", target, "", "Range", "bytes=0-2,9-12"); r.Code != 200 || !bytes.Equal(r.Body.Bytes(), data) {
		t.Fatal("unexpected multipart range response")
	}
	if r := p.do(t, "GET", WebPrefix+"/"+transfer.ID+"/zip", "", "Range", "bytes=0-2"); r.Code != 200 || r.Body.Len() <= 3 {
		t.Fatal("streaming ZIP was split")
	}
	// Replace the file with one of the same size and modification time.
	file := filepath.Join(dir, "data", "inbox", transfer.ID, "test.bin")
	orig, err := os.Stat(file)
	must(t, err)
	newer := bytes.Repeat([]byte("z"), len(data))
	must(t, os.WriteFile(file+".new", newer, 0600))
	must(t, os.Chtimes(file+".new", orig.ModTime(), orig.ModTime()))
	must(t, os.Rename(file+".new", file))
	full := p.do(t, "GET", target, "", "Range", "bytes=10-", "If-Range", tag)
	if full.Code != 200 || full.Header().Get("ETag") == tag || !bytes.Equal(full.Body.Bytes(), newer) {
		t.Fatal("stale validator did not restart the download")
	}
}
