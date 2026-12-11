package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type fakeModule struct{ ran chan struct{} }

func (f *fakeModule) Name() string { return "fake" }
func (f *fakeModule) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+Prefix+"fake", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]string{"hello": "desk"})
	})
}
func (f *fakeModule) Run(ctx context.Context) { close(f.ran); <-ctx.Done() }

func TestPlatformServesModules(t *testing.T) {
	m := &fakeModule{ran: make(chan struct{})}
	p := New(m)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	var health struct {
		OK      bool     `json:"ok"`
		Modules []string `json:"modules"`
	}
	resp, err := http.Get(srv.URL + "/desk-api/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil || !health.OK || len(health.Modules) != 1 || health.Modules[0] != "fake" {
		t.Fatalf("healthz = %+v, %v", health, err)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("healthz should not be cached")
	}
	r2, err := http.Get(srv.URL + "/desk-api/fake")
	if err != nil || r2.StatusCode != http.StatusOK {
		t.Fatalf("module call: %v %v", r2.StatusCode, err)
	}
	r2.Body.Close()
	r3, _ := http.Post(srv.URL+"/desk-api/fake", "application/json", nil)
	if r3.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST to a GET call = %d", r3.StatusCode)
	}
	r3.Body.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	select {
	case <-m.ran:
	case <-time.After(2 * time.Second):
		t.Fatal("module did not run")
	}
	cancel()
	<-done
}
