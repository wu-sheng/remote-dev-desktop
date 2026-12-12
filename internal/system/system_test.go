package system

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func getJSON(t *testing.T, url string, v any) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("%s: headers %v", url, resp.Header)
	}
	if v != nil {
		if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
			t.Fatalf("%s: %v", url, err)
		}
	}
	return resp.StatusCode
}

func serve(t *testing.T, m *Module) string {
	mux := http.NewServeMux()
	m.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/desk-api/system"
}

func TestServeReport(t *testing.T) {
	h := newFakeHost(t)
	m := h.module()
	url := serve(t, m)
	m.samples.take()

	var first Report
	if code := getJSON(t, url, &first); code != http.StatusOK || len(first.Samples) != 1 {
		t.Fatalf("first: %d %+v", code, first)
	}
	// A poll before the next sample gets nothing new, and takes no sample.
	h.advance(time.Second)
	var next Report
	cursor := fmt.Sprintf("%s?run=%s&since=%d", url, first.Run, first.Samples[0].Seq)
	if getJSON(t, cursor, &next); len(next.Samples) != 0 || m.samples.seq != 1 {
		t.Errorf("before the next sample: %+v, %d taken", next.Samples, m.samples.seq)
	}
	// The next poll, with the run and the last sample it has, gets only the new sample.
	h.advance(4 * time.Second)
	m.samples.take()
	getJSON(t, cursor, &next)
	if len(next.Samples) != 1 || next.Samples[0].Seq != 2 || next.Run != first.Run {
		t.Errorf("next: %+v", next.Samples)
	}
	for _, bad := range []string{"?since=x", "?since=-1", "?since=1.5"} {
		var e map[string]string
		if code := getJSON(t, url+bad, &e); code != http.StatusBadRequest || e["error"] == "" {
			t.Errorf("%s: %d %v", bad, code, e)
		}
	}
	resp, err := http.Post(url, "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d", resp.StatusCode)
	}

	// Sampling stopped before its first sample (the service is shutting down): no report.
	stopped := h.module()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	stopped.Run(ctx)
	var e map[string]string
	if code := getJSON(t, serve(t, stopped), &e); code != http.StatusServiceUnavailable || e["error"] == "" {
		t.Errorf("stopped: %d %v", code, e)
	}
}

func TestServeProcesses(t *testing.T) {
	h := newFakeHost(t)
	f := newFakeProcs(t)
	f.proc(1, "init", 10, 1, 100)
	f.proc(2, "worker", 20, 2, 50)
	m := New(Options{Proc: f.dir, Sys: h.sys, Now: func() time.Time { return f.now }, statfs: h.statfs, sleep: f.reader().sleep})
	url := serve(t, m) + "/processes"

	var l ProcessList
	if code := getJSON(t, url+"?sort=memory&limit=1", &l); code != http.StatusOK || l.Sort != "memory" || len(l.Processes) != 1 || l.Processes[0].Name != "init" {
		t.Errorf("by memory: %d %+v", code, l)
	}
	if code := getJSON(t, url, &l); code != http.StatusOK || l.Sort != "cpu" || len(l.Processes) != 2 {
		t.Errorf("default: %d %+v", code, l)
	}
	for _, bad := range []string{"?sort=name", "?limit=0", "?limit=31", "?limit=x"} {
		var e map[string]string
		if code := getJSON(t, url+bad, &e); code != http.StatusBadRequest || e["error"] == "" {
			t.Errorf("%s: %d %v", bad, code, e)
		}
	}
	gone := New(Options{Proc: filepath.Join(f.dir, "missing"), Sys: h.sys, statfs: h.statfs})
	var e map[string]string
	if code := getJSON(t, serve(t, gone)+"/processes", &e); code != http.StatusServiceUnavailable || e["error"] == "" {
		t.Errorf("no /proc: %d %v", code, e)
	}
}

// On Linux the module reads this machine: at least its CPUs, memory and the processes.
func TestReadsThisHost(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads Linux's /proc")
	}
	m := New(Options{})
	m.samples.take()
	r, err := m.samples.report(t.Context(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.Errors["cpu"] != "" || r.Errors["memory"] != "" || r.Host.CPUs < 1 || r.Samples[0].Memory == nil || r.Samples[0].Memory.Total == 0 {
		t.Fatalf("report = %+v", r)
	}
	if _, err := json.Marshal(r); err != nil {
		t.Fatal(err)
	}
	l, err := m.top.list(t.Context(), "cpu", 5)
	if err != nil || l.Total < 1 || len(l.Processes) == 0 {
		t.Fatalf("processes = %+v, %v", l, err)
	}
}
