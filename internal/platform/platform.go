// Package platform is the backend of the remote development desktop: one HTTP server on
// loopback, behind the HAProxy login, that serves the desktop page and the calls its top
// bar makes. Each feature is a Module; API calls live under /desk-api/.
package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"sync"
)

// Prefix is the path every platform API call lives under; HAProxy routes it (and the
// /desktop page) here.
const Prefix = "/desk-api/"

// Module is one feature of the platform, such as agent usage.
type Module interface {
	// Name identifies the module, e.g. "usage".
	Name() string
	// Register adds the module's handlers to mux: API calls under Prefix, pages at the
	// paths HAProxy routes to the platform.
	Register(mux *http.ServeMux)
	// Run does the module's background work until ctx ends.
	Run(ctx context.Context)
}

// Platform hosts the modules.
type Platform struct {
	modules []Module
	mux     *http.ServeMux
}

// New builds a platform serving the given modules.
func New(modules ...Module) *Platform {
	p := &Platform{modules: modules, mux: http.NewServeMux()}
	for _, m := range modules {
		m.Register(p.mux)
	}
	p.mux.HandleFunc("GET "+Prefix+"healthz", func(w http.ResponseWriter, r *http.Request) {
		names := make([]string, 0, len(p.modules))
		for _, m := range p.modules {
			names = append(names, m.Name())
		}
		sort.Strings(names)
		WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "modules": names})
	})
	return p
}

// Handler serves every module's calls.
func (p *Platform) Handler() http.Handler { return p.mux }

// Run runs every module until ctx ends.
func (p *Platform) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, m := range p.modules {
		wg.Add(1)
		go func(m Module) {
			defer wg.Done()
			m.Run(ctx)
		}(m)
	}
	wg.Wait()
}

// WriteJSON writes v as an uncached JSON response.
func WriteJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
