package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// clock is a settable time for the tests; it starts on a fixed instant.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time) { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// newTestChannels keeps its file in a temporary directory: the tests never touch the real one.
func newTestChannels(t *testing.T) (*Channels, *clock, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state", "channels.json")
	clk := &clock{t: time.UnixMilli(1_800_000_000_000)}
	c := NewChannels(path, nil)
	c.now = clk.now
	return c, clk, path
}

func readState(t *testing.T, path string) channelsState {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s channelsState
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		t.Fatalf("state %q: %v", b, err)
	}
	return s
}

func TestChannelsFileIsFixedUnderHome(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/elsewhere")
	if got := ChannelsFile("/home/u"); got != "/home/u/.local/state/remote-dev-desktop/channels.json" {
		t.Fatal(got)
	}
}

func TestChannelsModeSurvivesRestart(t *testing.T) {
	c, clk, path := newTestChannels(t)
	// NewChannels judges the file's freshness by the real clock: stay a little behind it, so
	// the restart below falls within freshFor and gets restartGrace.
	clk.set(time.Now().Add(-10 * time.Second).Truncate(time.Millisecond))
	c.refresh()
	if s := readState(t, path); s.Mode != ModeAuto || s.Online || s.WebAt != 0 || s.UpdatedAt != clk.now().UnixMilli() {
		t.Fatalf("initial state %+v", s)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(filepath.Dir(path)); fi.Mode().Perm() != 0o700 {
		t.Errorf("directory mode %v", fi.Mode().Perm())
	}
	// Active input in Auto records webAt and keeps Auto.
	clk.add(time.Second)
	c.Heartbeat("window-aaaa", true, false)
	web := clk.now().UnixMilli()
	if s := readState(t, path); s.Mode != ModeAuto || !s.Online || s.WebAt != web {
		t.Fatalf("active in auto: %+v", s)
	}
	v0 := c.Mode()
	v, err := c.SetMode(ModeLeaving)
	if err != nil || v.Mode != ModeLeaving || v.Rev <= v0.Rev {
		t.Fatalf("SetMode = %+v, %v", v, err)
	}
	// A passive heartbeat keeps Leaving and webAt.
	clk.add(time.Second)
	if v := c.Heartbeat("window-aaaa", false, false); v.Mode != ModeLeaving {
		t.Fatalf("passive heartbeat: %+v", v)
	}
	if s := readState(t, path); s.Mode != ModeLeaving || !s.Online || s.WebAt != web {
		t.Fatalf("state %+v", s)
	}

	// A restart keeps mode and webAt; the fresh online=true holds through restartGrace.
	c2 := NewChannels(path, nil)
	c2.now = clk.now
	clk.add(time.Second)
	c2.refresh()
	if s := readState(t, path); s.Mode != ModeLeaving || !s.Online || s.WebAt != web || s.UpdatedAt != clk.now().UnixMilli() {
		t.Fatalf("after restart %+v", s)
	}
	// Passive heartbeats after the restart keep Leaving.
	clk.add(time.Second)
	if v := c2.Heartbeat("window-bbbb", false, false); v.Mode != ModeLeaving {
		t.Fatalf("passive heartbeat after restart: %+v", v)
	}
	if s := readState(t, path); s.Mode != ModeLeaving || !s.Online || s.WebAt != web {
		t.Fatalf("passive after restart %+v", s)
	}
	// A third start still reads Leaving.
	c3 := NewChannels(path, nil)
	if c3.Mode().Mode != ModeLeaving {
		t.Fatal("Leaving lost on a second restart")
	}
	// Active input returns to Auto and records webAt in the same write.
	clk.add(time.Second)
	r0 := c2.Mode().Rev
	if v := c2.Heartbeat("window-bbbb", true, false); v.Mode != ModeAuto || v.Rev <= r0 {
		t.Fatalf("active heartbeat: %+v", v)
	}
	back := clk.now().UnixMilli()
	if s := readState(t, path); s.Mode != ModeAuto || !s.Online || s.WebAt != back {
		t.Fatalf("after active input %+v", s)
	}
	// An active "gone" (pagehide) never switches.
	if _, err := c2.SetMode(ModeLeaving); err != nil {
		t.Fatal(err)
	}
	if v := c2.Heartbeat("window-bbbb", true, true); v.Mode != ModeLeaving {
		t.Fatalf("active gone switched the mode: %+v", v)
	}
	// No temporary files are left behind.
	if es, _ := os.ReadDir(filepath.Dir(path)); len(es) != 1 {
		t.Errorf("directory holds %d entries", len(es))
	}
}

// After a restart from a stale file, online waits for a window.
func TestChannelsStaleOnlineHasNoGrace(t *testing.T) {
	c, clk, path := newTestChannels(t)
	clk.set(time.Now().Add(-freshFor - 10*time.Second)) // the file is stale by the real clock
	c.Heartbeat("window-aaaa", false, false)
	if _, err := c.SetMode(ModeLeaving); err != nil {
		t.Fatal(err)
	}
	c2 := NewChannels(path, nil)
	c2.now = clk.now
	c2.refresh()
	if s := readState(t, path); s.Mode != ModeLeaving || s.Online {
		t.Fatalf("stale restart %+v", s)
	}
}

func TestChannelsUnreadableFileStartsAuto(t *testing.T) {
	path := filepath.Join(t.TempDir(), "channels.json")
	if err := os.WriteFile(path, []byte(`{"mode":"away","webAt":5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c := NewChannels(path, nil)
	if v := c.Mode(); v.Mode != ModeAuto {
		t.Fatalf("mode %q", v.Mode)
	}
}

func TestChannelsWriteFailureKeepsOldMode(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := NewChannels(filepath.Join(blocker, "channels.json"), nil) // its directory cannot be made
	if _, err := c.SetMode(ModeLeaving); err == nil {
		t.Fatal("SetMode reported success without a file")
	}
	if c.Mode().Mode != ModeAuto {
		t.Fatal("the mode changed without being saved")
	}
}

func TestChannelsHeartbeatsExpire(t *testing.T) {
	c, clk, path := newTestChannels(t)
	c.Heartbeat("window-aaaa", false, false)
	if s := readState(t, path); !s.Online || s.WebAt != 0 {
		t.Fatalf("a load alone: %+v", s)
	}
	clk.add(40 * time.Second)
	c.Heartbeat("window-bbbb", false, false)
	clk.add(40 * time.Second) // aaaa is 80 s old, bbbb 40 s
	c.refresh()
	if s := readState(t, path); !s.Online {
		t.Fatal("bbbb should still be online")
	}
	c.Heartbeat("window-bbbb", false, true) // pagehide
	if s := readState(t, path); s.Online {
		t.Fatal("online after the last window left")
	}
	c.Heartbeat("window-cccc", false, false)
	clk.add(windowTTL + time.Second)
	c.refresh()
	if s := readState(t, path); s.Online || s.UpdatedAt != clk.now().UnixMilli() {
		t.Fatalf("an abandoned window: %+v", s)
	}
}

func TestChannelsWindowCap(t *testing.T) {
	c, clk, _ := newTestChannels(t)
	for i := 0; i < maxWindows+10; i++ {
		c.Heartbeat(fmt.Sprintf("window-%04d", i), false, false)
		clk.add(time.Millisecond)
	}
	if n := len(c.windows); n != maxWindows {
		t.Fatalf("%d windows", n)
	}
	if _, ok := c.windows["window-0000"]; ok {
		t.Fatal("the oldest window was kept")
	}
}

func TestChannelsRun(t *testing.T) {
	c, _, path := newTestChannels(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Run wrote nothing")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
}

// post sends a body to the API as the desktop page would, with changes applied.
func post(t *testing.T, srv *httptest.Server, path, body string, edit func(*http.Request)) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Desk-Request", "1")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if edit != nil {
		edit(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestChannelsAPI(t *testing.T) {
	c, _, path := newTestChannels(t)
	mux := http.NewServeMux()
	c.register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	r := post(t, srv, "/desk-api/channels/mode", `{"mode":"leaving"}`, nil)
	var v view
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil || r.StatusCode != 200 || v.Mode != ModeLeaving {
		t.Fatalf("set mode: %d %+v %v", r.StatusCode, v, err)
	}
	if r.Header.Get("Cache-Control") != "no-store" {
		t.Error("answers must not be cached")
	}
	if readState(t, path).Mode != ModeLeaving {
		t.Fatal("mode not written")
	}
	g, _ := http.Get(srv.URL + "/desk-api/channels")
	var gv view
	_ = json.NewDecoder(g.Body).Decode(&gv)
	g.Body.Close()
	if gv != v || g.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("GET = %+v", gv)
	}
	// A passive heartbeat keeps Leaving.
	r = post(t, srv, "/desk-api/channels/heartbeat", `{"id":"abcdefgh12345678"}`, nil)
	if s := readState(t, path); r.StatusCode != 200 || s.Mode != ModeLeaving || !s.Online || s.WebAt != 0 {
		t.Fatalf("passive heartbeat: %d %+v", r.StatusCode, s)
	}

	refused := []struct {
		name, path, body string
		edit             func(*http.Request)
		code             int
	}{
		{"no header", "mode", `{"mode":"auto"}`, func(r *http.Request) { r.Header.Del("X-Desk-Request") }, 403},
		{"other origin", "mode", `{"mode":"auto"}`, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, 403},
		{"no origin", "mode", `{"mode":"auto"}`, func(r *http.Request) { r.Header.Del("Origin") }, 403},
		{"cross-site fetch", "mode", `{"mode":"auto"}`, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, 403},
		{"form body", "mode", `{"mode":"auto"}`, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
		{"bad mode", "mode", `{"mode":"away"}`, nil, 400},
		{"extra field", "mode", `{"mode":"auto","x":1}`, nil, 400},
		{"two values", "mode", `{"mode":"auto"}{}`, nil, 400},
		{"too big", "mode", `{"mode":"` + strings.Repeat("a", 600) + `"}`, nil, 413},
		{"bad id", "heartbeat", `{"id":"../x","active":true}`, nil, 400},
		{"short id", "heartbeat", `{"id":"abc","active":true}`, nil, 400},
		{"heartbeat no header", "heartbeat", `{"id":"abcdefgh12345678","active":true}`, func(r *http.Request) { r.Header.Del("X-Desk-Request") }, 403},
		{"heartbeat other origin", "heartbeat", `{"id":"abcdefgh12345678","active":true}`, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, 403},
		{"heartbeat extra field", "heartbeat", `{"id":"abcdefgh12345678","active":true,"x":1}`, nil, 400},
		{"heartbeat form body", "heartbeat", `{"id":"abcdefgh12345678","active":true}`, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
	}
	for _, tc := range refused {
		if r := post(t, srv, "/desk-api/channels/"+tc.path, tc.body, tc.edit); r.StatusCode != tc.code {
			t.Errorf("%s: %d, want %d", tc.name, r.StatusCode, tc.code)
		}
	}
	if s := readState(t, path); c.Mode().Mode != ModeLeaving || s.Mode != ModeLeaving || s.WebAt != 0 {
		t.Fatalf("a refused request changed the state: %q %+v", c.Mode().Mode, s)
	}
	// Active input from the web returns to Auto.
	r = post(t, srv, "/desk-api/channels/heartbeat", `{"id":"abcdefgh12345678","active":true}`, nil)
	var hv view
	if err := json.NewDecoder(r.Body).Decode(&hv); err != nil || r.StatusCode != 200 || hv.Mode != ModeAuto || hv.Rev <= v.Rev {
		t.Fatalf("active heartbeat: %d %+v %v", r.StatusCode, hv, err)
	}
	if s := readState(t, path); s.Mode != ModeAuto || s.WebAt == 0 {
		t.Fatalf("after active heartbeat %+v", s)
	}
	if r := post(t, srv, "/desk-api/channels/mode", `{"mode":"auto"}`, func(r *http.Request) {
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
	}); r.StatusCode != 200 {
		t.Errorf("JSON with a charset: %d", r.StatusCode)
	}
}

// Many windows and mode changes at once leave a whole, valid file and a consistent mode.
func TestChannelsConcurrent(t *testing.T) {
	c, _, path := newTestChannels(t)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				id := fmt.Sprintf("window-%02d", i)
				c.Heartbeat(id, j%3 == 0, j == 19)
				if j%5 == 0 {
					m := ModeAuto
					if (i+j)%2 == 0 {
						m = ModeLeaving
					}
					if _, err := c.SetMode(m); err != nil {
						t.Error(err)
					}
				}
				c.refresh()
			}
		}(i)
	}
	wg.Wait()
	c.refresh()
	if s := readState(t, path); s.Mode != c.Mode().Mode || s.Online {
		t.Fatalf("state %+v, mode %q", s, c.Mode().Mode)
	}
}
