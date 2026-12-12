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
	slackUp(c) // the plugin's status file is tested on its own
	return c, clk, path
}

// slackUp makes c see Slack as connected, without a status file.
func slackUp(c *Channels) *Channels {
	c.slack = func(time.Time) slackInfo { return slackInfo{connected: true} }
	return c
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
	if !s.AutoLeave {
		t.Fatalf("state %q does not advertise autoLeave", b)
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
	c2 := slackUp(NewChannels(path, nil))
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
	c3 := slackUp(NewChannels(path, nil))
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
	c2 := slackUp(NewChannels(path, nil))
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
	slackUp(c)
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

// writeSlackStatus writes the plugin's status file beside path's channels file.
func writeSlackStatus(t *testing.T, channels, body string, mode os.FileMode) string {
	t.Helper()
	p := SlackStatusFile(channels)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(p)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSlackStatusFileIsBesideChannels(t *testing.T) {
	if got := SlackStatusFile(ChannelsFile("/home/u")); got != "/home/u/.local/state/remote-dev-desktop/slack-status.json" {
		t.Fatal(got)
	}
}

func TestSlackConnectedFailsClosed(t *testing.T) {
	channels := filepath.Join(t.TempDir(), "state", "channels.json")
	now := time.UnixMilli(1_800_000_000_000)
	me := os.Getpid()
	alive := func(pid int) bool { return pid == me }
	ok := fmt.Sprintf(`{"connected":true,"updatedAt":%d,"pid":%d}`, now.UnixMilli()-5000, me)
	p := writeSlackStatus(t, channels, ok, 0o600)
	if !slackConnected(p, now, alive) {
		t.Fatal("a fresh, connected status from a live process must count")
	}
	if !slackConnected(p, now, processAlive) {
		t.Fatal("this test's own process is alive")
	}
	cases := []struct {
		name, body string
		mode       os.FileMode
	}{
		{"not connected", fmt.Sprintf(`{"connected":false,"updatedAt":%d,"pid":%d}`, now.UnixMilli(), me), 0o600},
		{"stale", fmt.Sprintf(`{"connected":true,"updatedAt":%d,"pid":%d}`, now.UnixMilli()-31000, me), 0o600},
		{"future", fmt.Sprintf(`{"connected":true,"updatedAt":%d,"pid":%d}`, now.UnixMilli()+60000, me), 0o600},
		{"dead process", fmt.Sprintf(`{"connected":true,"updatedAt":%d,"pid":%d}`, now.UnixMilli(), me+1), 0o600},
		{"zero pid", fmt.Sprintf(`{"connected":true,"updatedAt":%d,"pid":0}`, now.UnixMilli()), 0o600},
		{"negative pid", fmt.Sprintf(`{"connected":true,"updatedAt":%d,"pid":-1}`, now.UnixMilli()), 0o600},
		{"no pid", fmt.Sprintf(`{"connected":true,"updatedAt":%d}`, now.UnixMilli()), 0o600},
		{"no time", fmt.Sprintf(`{"connected":true,"pid":%d}`, me), 0o600},
		{"string flag", fmt.Sprintf(`{"connected":"true","updatedAt":%d,"pid":%d}`, now.UnixMilli(), me), 0o600},
		{"bad JSON", `{"connected":true`, 0o600},
		{"readable by others", ok, 0o644},
		{"too big", ok + strings.Repeat(" ", slackMaxSize), 0o600},
	}
	for _, tc := range cases {
		p := writeSlackStatus(t, channels, tc.body, tc.mode)
		if slackConnected(p, now, alive) {
			t.Errorf("%s: counted as connected", tc.name)
		}
	}
	// A symlink to a good file, a directory and a missing file are not connected either.
	good := filepath.Join(t.TempDir(), "good.json")
	if err := os.WriteFile(good, []byte(ok), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(p)
	if err := os.Symlink(good, p); err != nil {
		t.Fatal(err)
	}
	if slackConnected(p, now, alive) {
		t.Error("a symlink counted as connected")
	}
	_ = os.Remove(p)
	if slackConnected(p, now, alive) {
		t.Error("a missing file counted as connected")
	}
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if slackConnected(p, now, alive) {
		t.Error("a directory counted as connected")
	}
}

// Every answer says whether Slack is connected. While it is not, the mode cannot be chosen,
// passive, closing and refused heartbeats keep it as saved, and a person's input on the web
// still returns Leaving to Auto, so nothing goes to Slack after a reconnect. Once connected
// again, changes go through.
func TestChannelsSlackGate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state", "channels.json")
	clk := &clock{t: time.Now()}
	c := NewChannels(path, nil)
	c.now = clk.now
	mux := http.NewServeMux()
	c.register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	decode := func(r *http.Response) view {
		t.Helper()
		defer r.Body.Close()
		var v view
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	status := func(connected bool, at time.Time) {
		writeSlackStatus(t, path, fmt.Sprintf(`{"connected":%t,"updatedAt":%d,"pid":%d}`, connected, at.UnixMilli(), os.Getpid()), 0o600)
	}

	// No status file yet: disconnected, and a mode change is refused.
	g, _ := http.Get(srv.URL + "/desk-api/channels")
	if v := decode(g); v.Connected || v.Mode != ModeAuto {
		t.Fatalf("GET without a status file: %+v", v)
	}
	r := post(t, srv, "/desk-api/channels/mode", `{"mode":"leaving"}`, nil)
	if v := decode(r); r.StatusCode != http.StatusConflict || v.Connected || v.Mode != ModeAuto {
		t.Fatalf("mode while disconnected: %d %+v", r.StatusCode, v)
	}
	if _, err := os.Stat(path); err == nil && readState(t, path).Mode != ModeAuto {
		t.Fatal("a refused change was saved")
	}

	// Connected: the change goes through and is saved.
	status(true, clk.now())
	r = post(t, srv, "/desk-api/channels/mode", `{"mode":"leaving"}`, nil)
	if v := decode(r); r.StatusCode != 200 || !v.Connected || v.Mode != ModeLeaving {
		t.Fatalf("mode while connected: %d %+v", r.StatusCode, v)
	}
	r = post(t, srv, "/desk-api/channels/heartbeat", `{"id":"abcdefgh12345678"}`, nil)
	if v := decode(r); !v.Connected || v.Mode != ModeLeaving {
		t.Fatalf("heartbeat while connected: %+v", v)
	}

	// The status expires: heartbeats say so. A passive one, a closing one with active set and
	// one refused for its origin (as a page that is not the desktop's) keep Leaving.
	clk.add(slackFreshFor + time.Second)
	r = post(t, srv, "/desk-api/channels/heartbeat", `{"id":"abcdefgh12345678"}`, nil)
	v0 := decode(r)
	if r.StatusCode != 200 || v0.Connected || v0.Mode != ModeLeaving {
		t.Fatalf("passive heartbeat after expiry: %d %+v", r.StatusCode, v0)
	}
	r = post(t, srv, "/desk-api/channels/heartbeat", `{"id":"zzzzzzzz12345678","active":true,"gone":true}`, nil)
	if v := decode(r); r.StatusCode != 200 || v.Mode != ModeLeaving || v.Rev != v0.Rev {
		t.Fatalf("closing heartbeat after expiry: %d %+v", r.StatusCode, v)
	}
	r = post(t, srv, "/desk-api/channels/heartbeat", `{"id":"abcdefgh12345678","active":true}`, func(q *http.Request) {
		q.Header.Del("X-Desk-Request")
	})
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("heartbeat without the desktop's header: %d", r.StatusCode)
	}
	if s := readState(t, path); s.Mode != ModeLeaving || s.WebAt != 0 {
		t.Fatalf("state after passive heartbeats while disconnected: %+v", s)
	}

	// The mode cannot be chosen while disconnected.
	r = post(t, srv, "/desk-api/channels/mode", `{"mode":"auto"}`, nil)
	if v := decode(r); r.StatusCode != http.StatusConflict || v.Mode != ModeLeaving || v.Rev != v0.Rev {
		t.Fatalf("mode after expiry: %d %+v", r.StatusCode, v)
	}
	if readState(t, path).Mode != ModeLeaving {
		t.Fatal("a refused choice changed the saved mode")
	}

	// A person's input while disconnected returns Leaving to Auto, saved with webAt.
	clk.add(time.Second)
	r = post(t, srv, "/desk-api/channels/heartbeat", `{"id":"abcdefgh12345678","active":true}`, nil)
	v1 := decode(r)
	if r.StatusCode != 200 || v1.Connected || v1.Mode != ModeAuto || v1.Rev <= v0.Rev {
		t.Fatalf("active heartbeat after expiry: %d %+v (before %+v)", r.StatusCode, v1, v0)
	}
	if s := readState(t, path); s.Mode != ModeAuto || s.WebAt != clk.now().UnixMilli() || !s.Online {
		t.Fatalf("state after input while disconnected: %+v", s)
	}

	// Still no choosing: Leaving is refused and Auto stays.
	r = post(t, srv, "/desk-api/channels/mode", `{"mode":"leaving"}`, nil)
	if v := decode(r); r.StatusCode != http.StatusConflict || v.Mode != ModeAuto || v.Rev != v1.Rev {
		t.Fatalf("choosing Leaving while disconnected: %d %+v", r.StatusCode, v)
	}

	// The plugin says disconnected: still refused.
	status(false, clk.now())
	if r := post(t, srv, "/desk-api/channels/mode", `{"mode":"leaving"}`, nil); r.StatusCode != http.StatusConflict {
		t.Fatalf("mode while the plugin is disconnected: %d", r.StatusCode)
	}
	if readState(t, path).Mode != ModeAuto {
		t.Fatal("the saved mode changed while the plugin is disconnected")
	}

	// Recovery: connected again in Auto, as the person left it, and changes work.
	status(true, clk.now())
	g, _ = http.Get(srv.URL + "/desk-api/channels")
	if v := decode(g); !v.Connected || v.Mode != ModeAuto || v.Rev != v1.Rev {
		t.Fatalf("GET after recovery: %+v", v)
	}
	r = post(t, srv, "/desk-api/channels/mode", `{"mode":"leaving"}`, nil)
	if v := decode(r); r.StatusCode != 200 || !v.Connected || v.Mode != ModeLeaving {
		t.Fatalf("mode after recovery: %d %+v", r.StatusCode, v)
	}
}

// slackWith makes c see Slack as connected with the plugin's auto state a (nil: none).
func slackWith(c *Channels, a *pluginAuto) {
	c.slack = func(time.Time) slackInfo { return slackInfo{connected: true, auto: a} }
}

func autoString(p *int64) string {
	if p == nil {
		return "omitted"
	}
	return fmt.Sprint(*p)
}

func TestChannelsFileAdvertisesAutoLeave(t *testing.T) {
	c, _, path := newTestChannels(t)
	c.refresh()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"mode": true, "online": true, "webAt": true, "updatedAt": true, "autoLeave": true}
	for k := range m {
		if !want[k] {
			t.Errorf("unexpected key %q in %s", k, b)
		}
	}
	if m["autoLeave"] != true || len(m) != len(want) {
		t.Fatalf("state %s", b)
	}
	// A file written before autoLeave still loads.
	if err := os.WriteFile(path, []byte(`{"mode":"leaving","online":false,"webAt":7,"updatedAt":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c2 := NewChannels(path, nil); c2.mode != ModeLeaving || c2.webAt != 7 {
		t.Fatalf("legacy file: %q %d", c2.mode, c2.webAt)
	}
}

func TestReadSlackStatusAuto(t *testing.T) {
	channels := filepath.Join(t.TempDir(), "state", "channels.json")
	now := time.UnixMilli(1_800_000_000_000)
	ms := now.UnixMilli()
	me := os.Getpid()
	alive := func(pid int) bool { return pid == me }
	body := func(connected bool, auto string) string {
		s := fmt.Sprintf(`{"connected":%t,"updatedAt":%d,"pid":%d`, connected, ms-1000, me)
		if auto != "" {
			s += `,"auto":` + auto
		}
		return s + "}"
	}
	good := fmt.Sprintf(`{"webWindowMs":600000,"nativeWebAt":%d,"slackAt":%d,"slackWindowMs":300000}`, ms-5000, ms-9000)
	p := writeSlackStatus(t, channels, body(true, good), 0o600)
	got := readSlackStatus(p, now, alive)
	want := pluginAuto{WebWindowMs: 600000, NativeWebAt: ms - 5000, SlackAt: ms - 9000, SlackWindowMs: 300000}
	if !got.connected || got.auto == nil || *got.auto != want {
		t.Fatalf("good auto: %+v %+v", got, got.auto)
	}
	// Edges that are valid.
	for _, a := range []string{
		`{"webWindowMs":1,"nativeWebAt":0,"slackAt":0,"slackWindowMs":0}`,
		fmt.Sprintf(`{"webWindowMs":86400000,"nativeWebAt":%d,"slackAt":%d,"slackWindowMs":86400000}`, ms+2000, ms+2000),
	} {
		p := writeSlackStatus(t, channels, body(true, a), 0o600)
		if s := readSlackStatus(p, now, alive); !s.connected || s.auto == nil {
			t.Errorf("valid auto %s dropped", a)
		}
	}
	// A bad auto is dropped and the connection stands.
	bad := map[string]string{
		"null":                  `null`,
		"array":                 `[]`,
		"string":                `"x"`,
		"missing field":         `{"webWindowMs":600000,"nativeWebAt":0,"slackAt":0}`,
		"string field":          `{"webWindowMs":"600000","nativeWebAt":0,"slackAt":0,"slackWindowMs":0}`,
		"float field":           `{"webWindowMs":600000.5,"nativeWebAt":0,"slackAt":0,"slackWindowMs":0}`,
		"null field":            `{"webWindowMs":600000,"nativeWebAt":null,"slackAt":0,"slackWindowMs":0}`,
		"zero web window":       `{"webWindowMs":0,"nativeWebAt":0,"slackAt":0,"slackWindowMs":0}`,
		"huge web window":       `{"webWindowMs":86400001,"nativeWebAt":0,"slackAt":0,"slackWindowMs":0}`,
		"negative slack window": `{"webWindowMs":1000,"nativeWebAt":0,"slackAt":0,"slackWindowMs":-1}`,
		"huge slack window":     `{"webWindowMs":1000,"nativeWebAt":0,"slackAt":0,"slackWindowMs":86400001}`,
		"negative web at":       `{"webWindowMs":1000,"nativeWebAt":-1,"slackAt":0,"slackWindowMs":0}`,
		"future web at":         fmt.Sprintf(`{"webWindowMs":1000,"nativeWebAt":%d,"slackAt":0,"slackWindowMs":0}`, ms+2001),
		"future slack at":       fmt.Sprintf(`{"webWindowMs":1000,"nativeWebAt":0,"slackAt":%d,"slackWindowMs":0}`, ms+3_600_000),
		"overflow":              `{"webWindowMs":1000,"nativeWebAt":99999999999999999999,"slackAt":0,"slackWindowMs":0}`,
	}
	for name, a := range bad {
		p := writeSlackStatus(t, channels, body(true, a), 0o600)
		if s := readSlackStatus(p, now, alive); !s.connected || s.auto != nil {
			t.Errorf("%s: %+v", name, s)
		}
	}
	// Legacy: no auto at all.
	p = writeSlackStatus(t, channels, body(true, ""), 0o600)
	if s := readSlackStatus(p, now, alive); !s.connected || s.auto != nil {
		t.Errorf("legacy: %+v", s)
	}
	// Disconnected, stale or dead: no auto even when it is valid.
	for name, b := range map[string]string{
		"disconnected": body(false, good),
		"stale":        fmt.Sprintf(`{"connected":true,"updatedAt":%d,"pid":%d,"auto":%s}`, ms-31000, me, good),
		"dead":         fmt.Sprintf(`{"connected":true,"updatedAt":%d,"pid":%d,"auto":%s}`, ms, me+1, good),
	} {
		p := writeSlackStatus(t, channels, b, 0o600)
		if s := readSlackStatus(p, now, alive); s.connected || s.auto != nil {
			t.Errorf("%s: %+v", name, s)
		}
	}
	// Readable by others: nothing.
	p = writeSlackStatus(t, channels, body(true, good), 0o644)
	if s := readSlackStatus(p, now, alive); s.connected || s.auto != nil {
		t.Errorf("readable by others: %+v", s)
	}
}

func TestChannelsAutoIn(t *testing.T) {
	const window = 600_000
	c, clk, _ := newTestChannels(t)
	ms := func() int64 { return clk.now().UnixMilli() }
	a := &pluginAuto{WebWindowMs: window, SlackWindowMs: 300_000}
	slackWith(c, a)
	check := func(name, want string) {
		t.Helper()
		if got := autoString(c.Mode().AutoInMs); got != want {
			t.Errorf("%s: autoInMs %s, want %s", name, got, want)
		}
	}

	// No tab open: 0, even with no history.
	check("no tabs, no history", "0")
	// A tab open, no web input anywhere: omitted.
	c.Heartbeat("window-aaaa", false, false)
	check("no history", "omitted")
	// The plugin's own web input counts.
	a.NativeWebAt = ms() - 60_000
	check("native web input", fmt.Sprint(window-60_000))
	// Active input resets the countdown to the full window.
	clk.add(time.Second)
	c.Heartbeat("window-aaaa", true, false)
	check("active input", fmt.Sprint(window))
	// Passive heartbeats never reset it.
	clk.add(30 * time.Second)
	c.Heartbeat("window-aaaa", false, false)
	check("passive", fmt.Sprint(window-30_000))
	// A second tab keeps the desktop online after the first leaves.
	c.Heartbeat("window-bbbb", false, false)
	c.Heartbeat("window-aaaa", false, true)
	check("one of two tabs left", fmt.Sprint(window-30_000))
	// A tab past windowTTL no longer counts, before any sweep.
	clk.add(windowTTL + time.Second)
	check("tab expired", "0")
	c.Heartbeat("window-bbbb", false, false)
	// The newer of the two web inputs wins.
	a.NativeWebAt = ms() - 1000
	check("newer native", fmt.Sprint(window-1000))
	a.NativeWebAt = 0

	// Slack answered after the web input and within its window: 0.
	web := c.webAt
	a.SlackAt = ms() - 1000
	check("slack recent", "0")
	// Slack exactly as new as the web input counts as Slack's.
	a.SlackAt = web
	check("slack equals web", "0")
	// Slack's window elapsed: back to the web countdown.
	a.SlackWindowMs = ms() - web
	check("slack window boundary", fmt.Sprint(max(0, web+window-ms())))
	a.SlackWindowMs = 300_000
	// Slack older than the web input: the web countdown.
	a.SlackAt = web - 1
	check("slack older", fmt.Sprint(max(0, web+window-ms())))
	a.SlackAt = 0

	// The countdown ends at 0 and stays there, without changing the mode.
	clk.set(time.UnixMilli(web + window))
	c.Heartbeat("window-bbbb", false, false)
	r0 := c.Mode().Rev
	check("boundary", "0")
	clk.add(time.Hour)
	c.Heartbeat("window-bbbb", false, false)
	check("long past", "0")
	if v := c.Mode(); v.Mode != ModeAuto || v.Rev != r0 {
		t.Fatalf("the timer reaching zero changed the mode: %+v", v)
	}
	clk.set(time.UnixMilli(web + window - 1))
	check("one ms left", "1")

	// A local webAt from a clock far ahead is not used: the countdown is never above the window.
	clk.set(time.UnixMilli(web))
	c.webAt = web + 3_600_000
	c.Heartbeat("window-bbbb", false, false)
	check("future local webAt", "omitted")
	a.NativeWebAt = web - 10_000
	check("future local webAt, native used", fmt.Sprint(window-10_000))
	c.webAt, a.NativeWebAt = web, 0

	// Leaving, disconnected, or no plugin auto: omitted.
	if _, err := c.SetMode(ModeLeaving); err != nil {
		t.Fatal(err)
	}
	check("leaving", "omitted")
	c.Heartbeat("window-bbbb", true, false) // back to Auto
	check("back to auto", fmt.Sprint(window))
	slackWith(c, nil)
	check("legacy plugin", "omitted")
	c.slack = func(time.Time) slackInfo { return slackInfo{auto: a} }
	check("disconnected", "omitted")
}

// One heartbeat reads the plugin's status once.
func TestChannelsHeartbeatReadsStatusOnce(t *testing.T) {
	c, _, _ := newTestChannels(t)
	n := 0
	c.slack = func(time.Time) slackInfo { n++; return slackInfo{connected: true} }
	for _, tc := range []struct{ active, gone bool }{{false, false}, {true, false}, {false, true}} {
		n = 0
		c.Heartbeat("window-aaaa", tc.active, tc.gone)
		if n != 1 {
			t.Errorf("heartbeat %+v read the status %d times", tc, n)
		}
	}
	if _, err := c.SetMode(ModeLeaving); err != nil {
		t.Fatal(err)
	}
	n = 0
	c.Heartbeat("window-aaaa", true, false) // switches back to Auto
	if n != 1 {
		t.Errorf("switching heartbeat read the status %d times", n)
	}
	n = 0
	if _, err := c.SetMode(ModeLeaving); err != nil || n != 1 {
		t.Errorf("SetMode read the status %d times (%v)", n, err)
	}
}

// The real status file through the API: autoInMs is in the JSON, 0 included, and nothing else
// about the activity is.
func TestChannelsAutoAPI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "channels.json")
	clk := &clock{t: time.Now().Truncate(time.Millisecond)}
	c := NewChannels(path, nil)
	c.now = clk.now
	mux := http.NewServeMux()
	c.register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	status := func(auto string) {
		b := fmt.Sprintf(`{"connected":true,"updatedAt":%d,"pid":%d`, clk.now().UnixMilli(), os.Getpid())
		if auto != "" {
			b += `,"auto":` + auto
		}
		writeSlackStatus(t, path, b+"}", 0o600)
	}
	raw := func(r *http.Response) map[string]any {
		t.Helper()
		defer r.Body.Close()
		var m map[string]any
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		for k := range m {
			switch k {
			case "mode", "rev", "connected", "autoInMs":
			default:
				t.Errorf("answer exposes %q: %v", k, m)
			}
		}
		return m
	}
	get := func() map[string]any {
		t.Helper()
		g, err := http.Get(srv.URL + "/desk-api/channels")
		if err != nil {
			t.Fatal(err)
		}
		return raw(g)
	}
	auto := func(slackAt int64) string {
		return fmt.Sprintf(`{"webWindowMs":600000,"nativeWebAt":0,"slackAt":%d,"slackWindowMs":300000}`, slackAt)
	}

	status(auto(0))
	if m := get(); m["autoInMs"] != float64(0) || m["connected"] != true {
		t.Fatalf("no tabs: %v", m)
	}
	r := post(t, srv, "/desk-api/channels/heartbeat", `{"id":"abcdefgh12345678"}`, nil)
	if m := raw(r); m["autoInMs"] != nil || m["connected"] != true {
		t.Fatalf("a tab, no history: %v", m)
	}
	r = post(t, srv, "/desk-api/channels/heartbeat", `{"id":"abcdefgh12345678","active":true}`, nil)
	if m := raw(r); m["autoInMs"] != float64(600000) {
		t.Fatalf("active input: %v", m)
	}
	clk.add(10 * time.Second)
	status(auto(0))
	if m := get(); m["autoInMs"] != float64(590000) {
		t.Fatalf("10 s later: %v", m)
	}
	status(auto(clk.now().UnixMilli()))
	if m := get(); m["autoInMs"] != float64(0) {
		t.Fatalf("slack priority: %v", m)
	}
	// A malformed auto drops autoInMs but keeps the connection.
	status(`{"webWindowMs":"x"}`)
	if m := get(); m["autoInMs"] != nil || m["connected"] != true {
		t.Fatalf("bad auto: %v", m)
	}
	status("")
	if m := get(); m["autoInMs"] != nil || m["connected"] != true {
		t.Fatalf("legacy plugin: %v", m)
	}
	// Leaving: omitted.
	status(auto(0))
	r = post(t, srv, "/desk-api/channels/mode", `{"mode":"leaving"}`, nil)
	if m := raw(r); r.StatusCode != 200 || m["mode"] != ModeLeaving || m["autoInMs"] != nil {
		t.Fatalf("leaving: %d %v", r.StatusCode, m)
	}
	// Stale status: disconnected, omitted.
	r = post(t, srv, "/desk-api/channels/mode", `{"mode":"auto"}`, nil)
	_ = raw(r)
	clk.add(slackFreshFor + time.Second)
	if m := get(); m["autoInMs"] != nil || m["connected"] != false {
		t.Fatalf("stale status: %v", m)
	}
}
