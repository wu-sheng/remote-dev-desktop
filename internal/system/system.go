// Package system is the platform's read-only view of this machine's health, for the
// desktop's System panel: CPU, memory, disk space, and disk and network throughput over the
// last minutes, and the top processes on demand. It reads Linux's procfs and sysfs and calls
// statfs; it runs nothing and needs no more than the user's rights.
//
// Nothing is read while nobody watches: a sample is taken when a client asks and the newest
// one is due for a successor (every 5 seconds), so the panel's polling drives the sampling,
// any number of clients share one series, and sampling stops when the panels close.
package system

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

// Options configures the module; the zero value reads this machine.
type Options struct {
	Proc   string        // procfs; /proc when empty
	Sys    string        // sysfs; /sys when empty
	Every  time.Duration // the interval between samples while a client watches; 5s when zero
	Window time.Duration // how far back samples are kept and served; 15 minutes when zero
	Now    func() time.Time

	statfs func(string) (fsSpace, error)              // tests
	sleep  func(context.Context, time.Duration) error // tests
}

// Module serves GET /desk-api/system and GET /desk-api/system/processes.
type Module struct {
	samples *sampler
	top     *topReader
}

// New returns the system module.
func New(opt Options) *Module {
	if opt.Proc == "" {
		opt.Proc = "/proc"
	}
	if opt.Sys == "" {
		opt.Sys = "/sys"
	}
	if opt.Every <= 0 {
		opt.Every = 5 * time.Second
	}
	if opt.Window <= 0 {
		opt.Window = 15 * time.Minute
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.statfs == nil {
		opt.statfs = statfs
	}
	if opt.sleep == nil {
		opt.sleep = sleepCtx
	}
	return &Module{
		samples: newSampler(opt.Proc, opt.Sys, opt.statfs, opt.Every, opt.Window, opt.Now),
		top:     &topReader{proc: opt.Proc, now: opt.Now, sleep: opt.sleep, pageSize: uint64(os.Getpagesize())},
	}
}

// Name is the module name on the platform.
func (*Module) Name() string { return "system" }

// Register adds the module's calls.
func (m *Module) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+platform.Prefix+"system", m.serveReport)
	mux.HandleFunc("GET "+platform.Prefix+"system/processes", m.serveProcesses)
}

// Run has no background work: samples are taken when clients ask for them.
func (*Module) Run(ctx context.Context) { <-ctx.Done() }

// serveReport answers the newest reading and the samples after ?since=<seq> of ?run=<run>.
func (m *Module) serveReport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var since int64
	if v := q.Get("since"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			platform.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "since must be a sample number"})
			return
		}
		since = n
	}
	platform.WriteJSON(w, http.StatusOK, m.samples.report(q.Get("run"), since))
}

// serveProcesses answers the top processes: ?sort=cpu (the default) or memory, ?limit=1–30.
func (m *Module) serveProcesses(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	by := q.Get("sort")
	if by == "" {
		by = "cpu"
	}
	if by != "cpu" && by != "memory" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "sort must be cpu or memory"})
		return
	}
	limit := topDefault
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > topMax {
			platform.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be 1 to " + strconv.Itoa(topMax)})
			return
		}
		limit = n
	}
	list, err := m.top.list(r.Context(), by, limit)
	if err != nil {
		if r.Context().Err() != nil {
			return // the client went away
		}
		platform.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "processes unavailable: " + err.Error()})
		return
	}
	platform.WriteJSON(w, http.StatusOK, list)
}
