package desktop

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServesDesktopPage(t *testing.T) {
	mux := http.NewServeMux()
	New("Sheng").Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/desktop")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "<title>Sheng&#39;s Remote Development Desktop</title>") {
		t.Fatalf("status %d, body %.80q", resp.StatusCode, body)
	}
	for k, want := range map[string]string{"X-Frame-Options": "DENY", "Cache-Control": "no-store"} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-src 'self'") {
		t.Errorf("CSP = %q", resp.Header.Get("Content-Security-Policy"))
	}
	head, _ := http.Head(srv.URL + "/desktop")
	if head.StatusCode != http.StatusOK {
		t.Errorf("HEAD = %d", head.StatusCode)
	}
}
