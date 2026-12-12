package desktop

// The global Slack mode of the AoE Channels plugin, set from the desktop's top bar, and the
// web presence the plugin reads beside it. The plugin is a separate program; its contract is
// the file ChannelsFile, written atomically (mode 600) as
//
//	{"mode": "auto"|"leaving", "online": bool, "webAt": <ms>, "updatedAt": <ms>, "autoLeave": true}
//
// autoLeave tells the plugin this desktop shows its automatic leave countdown. Every time is in
// this server's Unix epoch milliseconds. mode and webAt (the latest
// explicit human input on a desktop tab, 0 before any) survive restarts; online is true while
// at least one desktop window sends heartbeats; updatedAt is refreshed at least every
// refreshEvery, so the plugin can tell a stopped server from an idle one.
//
// The plugin reports its Slack connection beside it, in SlackStatusFile, as
//
//	{"connected": bool, "updatedAt": <ms>, "pid": <pid>,
//	 "auto": {"webWindowMs": <ms>, "nativeWebAt": <ms>, "slackAt": <ms>, "slackWindowMs": <ms>}}
//
// auto is optional (older plugins leave it out); see autoIn for how it is used. A malformed
// auto is ignored and leaves the connection as the rest of the file says. The plugin refreshes
// the file every 10 seconds. Slack counts as connected only while that file is a small private
// regular file of this user, says connected, is at most slackFreshFor old and names a live
// process; anything else is disconnected. The mode can be chosen only while connected; a
// person's input on the web still returns Leaving to Auto while disconnected, so a stale
// Leaving cannot send questions to Slack once it reconnects.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

const (
	ModeAuto    = "auto"
	ModeLeaving = "leaving"

	// csrfHeader must be on every POST, as on the demos' DELETE: another site cannot send it
	// without a CORS preflight, which this server never allows.
	csrfHeader = "X-Desk-Request"

	refreshEvery = 10 * time.Second // updatedAt's refresh, and how often abandoned windows are swept
	windowTTL    = 75 * time.Second // a window without a heartbeat for this long is gone (hidden tabs' timers run once a minute)
	maxWindows   = 64               // open windows tracked; the oldest goes first
	maxBody      = 512              // bytes of a request body

	// restartGrace keeps a fresh online=true from before a restart while tabs reconnect, so
	// the plugin does not flush to Slack on a server restart alone.
	restartGrace = 20 * time.Second
	freshFor     = 3 * refreshEvery // how recent updatedAt must be for restartGrace

	slackFreshFor = 30 * time.Second // how recent the plugin's Slack status must be
	slackSkew     = 2 * time.Second  // how far in the future its updatedAt may be
	slackMaxSize  = 1024             // bytes of the status file

	maxAutoWindow = 24 * 60 * 60 * 1000 // ms: the longest webWindowMs or slackWindowMs accepted
)

// ErrSlackDisconnected refuses a mode change while Slack is not connected.
var ErrSlackDisconnected = errors.New("Slack is not connected")

// SlackStatusFile is the plugin's Slack status, beside the channels file.
func SlackStatusFile(channelsFile string) string {
	return filepath.Join(filepath.Dir(channelsFile), "slack-status.json")
}

// pluginAuto is the plugin's automatic leave state, as read from its status file.
type pluginAuto struct {
	WebWindowMs   int64 // how long after the latest web input the plugin leaves on its own
	NativeWebAt   int64 // the latest web input the plugin saw itself (0: none)
	SlackAt       int64 // the latest answer from Slack (0: none)
	SlackWindowMs int64 // how long Slack activity keeps the plugin in Slack
}

// slackInfo is one read of the plugin's status file.
type slackInfo struct {
	connected bool
	auto      *pluginAuto // only when connected and the file holds a valid auto
}

// slackConnected is whether the plugin's status file says connected; see readSlackStatus.
func slackConnected(path string, now time.Time, alive func(int) bool) bool {
	return readSlackStatus(path, now, alive).connected
}

// readSlackStatus reads the plugin's status file and fails closed: only a private regular file
// (no symlink) owned by this user, small, with connected true, a fresh updatedAt and a live pid
// counts. alive reports whether a pid is a live local process. The optional auto is kept only
// when it is valid; otherwise it is dropped and the connection stands.
func readSlackStatus(path string, now time.Time, alive func(int) bool) slackInfo {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return slackInfo{}
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 || fi.Size() > slackMaxSize {
		return slackInfo{}
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return slackInfo{}
	}
	b, err := io.ReadAll(io.LimitReader(f, slackMaxSize+1))
	if err != nil || len(b) > slackMaxSize {
		return slackInfo{}
	}
	var s struct {
		Connected *bool           `json:"connected"`
		UpdatedAt *int64          `json:"updatedAt"`
		PID       *int64          `json:"pid"`
		Auto      json.RawMessage `json:"auto"`
	}
	if json.Unmarshal(b, &s) != nil || s.Connected == nil || s.UpdatedAt == nil || s.PID == nil || !*s.Connected {
		return slackInfo{}
	}
	age := now.UnixMilli() - *s.UpdatedAt
	if age < -slackSkew.Milliseconds() || age > slackFreshFor.Milliseconds() {
		return slackInfo{}
	}
	if *s.PID <= 0 || *s.PID > 1<<22 || !alive(int(*s.PID)) {
		return slackInfo{}
	}
	return slackInfo{connected: true, auto: parseAuto(s.Auto, now)}
}

// parseAuto checks the plugin's auto object: an object with all four fields as integers,
// timestamps from 0 to now (plus slackSkew), webWindowMs from 1 and slackWindowMs from 0, both
// up to maxAutoWindow. Anything else is nil.
func parseAuto(raw json.RawMessage, now time.Time) *pluginAuto {
	if len(raw) == 0 || raw[0] != '{' {
		return nil // absent, null or not an object
	}
	var a struct {
		WebWindowMs   *int64 `json:"webWindowMs"`
		NativeWebAt   *int64 `json:"nativeWebAt"`
		SlackAt       *int64 `json:"slackAt"`
		SlackWindowMs *int64 `json:"slackWindowMs"`
	}
	if json.Unmarshal(raw, &a) != nil || a.WebWindowMs == nil || a.NativeWebAt == nil || a.SlackAt == nil || a.SlackWindowMs == nil {
		return nil
	}
	latest := now.UnixMilli() + slackSkew.Milliseconds()
	stamp := func(v int64) bool { return v >= 0 && v <= latest }
	if *a.WebWindowMs < 1 || *a.WebWindowMs > maxAutoWindow || *a.SlackWindowMs < 0 || *a.SlackWindowMs > maxAutoWindow ||
		!stamp(*a.NativeWebAt) || !stamp(*a.SlackAt) {
		return nil
	}
	return &pluginAuto{WebWindowMs: *a.WebWindowMs, NativeWebAt: *a.NativeWebAt, SlackAt: *a.SlackAt, SlackWindowMs: *a.SlackWindowMs}
}

// processAlive is whether pid is a live process this user may signal.
func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// ChannelsFile is the plugin's fixed state file under home. It deliberately ignores
// $XDG_STATE_HOME: the plugin looks for it at this one path.
func ChannelsFile(home string) string {
	return filepath.Join(home, ".local", "state", "remote-dev-desktop", "channels.json")
}

// channelsState is the file's content.
type channelsState struct {
	Mode      string `json:"mode"`
	Online    bool   `json:"online"`
	WebAt     int64  `json:"webAt"`
	UpdatedAt int64  `json:"updatedAt"`
	AutoLeave bool   `json:"autoLeave"` // always true: this desktop shows the automatic leave countdown
}

// Channels keeps the mode and presence and writes them to the plugin's file.
type Channels struct {
	path  string
	log   *slog.Logger
	now   func() time.Time
	slack func(now time.Time) slackInfo // the plugin's Slack status, read once per answer

	mu      sync.Mutex // guards everything below and serializes writes
	mode    string
	webAt   int64
	rev     int64                // grows on every mode change, so a page can drop answers older than its own change
	windows map[string]time.Time // window id → last heartbeat
	online  bool                 // as last written
	graceAt time.Time            // until then online stays true after a restart; cleared by a tab's heartbeat
}

// NewChannels reads the mode and webAt kept in path, if any; a missing or unreadable file
// starts in Auto with no web activity. Nothing is written until Run or a request.
func NewChannels(path string, log *slog.Logger) *Channels {
	if log == nil {
		log = slog.Default()
	}
	c := &Channels{path: path, log: log, now: time.Now, mode: ModeAuto, windows: map[string]time.Time{}}
	status := SlackStatusFile(path)
	c.slack = func(now time.Time) slackInfo { return readSlackStatus(status, now, processAlive) }
	c.rev = c.now().UnixMilli()
	if b, err := os.ReadFile(path); err == nil {
		var s channelsState
		if json.Unmarshal(b, &s) == nil && validMode(s.Mode) && s.WebAt >= 0 {
			c.mode, c.webAt = s.Mode, s.WebAt
			if age := c.now().UnixMilli() - s.UpdatedAt; s.Online && age >= 0 && age <= freshFor.Milliseconds() {
				c.graceAt, c.online = c.now().Add(restartGrace), true // as on disk
			}
		} else {
			log.Warn("channels state unreadable; starting in auto", "path", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		log.Warn("channels state unreadable; starting in auto", "error", err)
	}
	return c
}

func validMode(m string) bool { return m == ModeAuto || m == ModeLeaving }

// sweep drops windows past windowTTL; c.mu held.
func (c *Channels) sweep(now time.Time) {
	for id, at := range c.windows {
		if now.Sub(at) > windowTTL {
			delete(c.windows, id)
		}
	}
}

// onlineAt is whether a window is open, or the restart grace still runs; c.mu held.
func (c *Channels) onlineAt(now time.Time) bool {
	return len(c.windows) > 0 || now.Before(c.graceAt)
}

// openAt is onlineAt without sweeping: windows past windowTTL do not count; c.mu held.
func (c *Channels) openAt(now time.Time) bool {
	if now.Before(c.graceAt) {
		return true
	}
	for _, at := range c.windows {
		if now.Sub(at) <= windowTTL {
			return true
		}
	}
	return false
}

// write saves the state atomically: a private temporary file in the same directory, synced
// and renamed over the old one. c.mu held.
func (c *Channels) write(now time.Time) error {
	online := c.onlineAt(now)
	b, _ := json.Marshal(channelsState{Mode: c.mode, Online: online, WebAt: c.webAt, UpdatedAt: now.UnixMilli(), AutoLeave: true})
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".channels-*.tmp") // mode 600
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, c.path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	c.online = online
	return nil
}

// refresh sweeps and rewrites the file with a fresh updatedAt.
func (c *Channels) refresh() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.sweep(now)
	if err := c.write(now); err != nil {
		c.log.Warn("channels state not written", "error", err)
	}
}

// view is what every answer carries: the mode, its revision, whether Slack is connected and,
// in a connected Auto with the plugin's auto state, the milliseconds until the plugin leaves
// for Slack on its own (0: it already does).
type view struct {
	Mode      string `json:"mode"`
	Rev       int64  `json:"rev"`
	Connected bool   `json:"connected"`
	AutoInMs  *int64 `json:"autoInMs,omitempty"`
}

// viewLocked builds an answer from one read of the plugin's status; c.mu held.
func (c *Channels) viewLocked(now time.Time, s slackInfo) view {
	v := view{Mode: c.mode, Rev: c.rev, Connected: s.connected}
	if s.connected && c.mode == ModeAuto && s.auto != nil {
		v.AutoInMs = c.autoIn(now, s.auto)
	}
	return v
}

// autoIn is how long until the plugin, in Auto, sends questions to Slack: 0 while Slack was
// answered after the latest web input and within slackWindowMs, 0 with no desktop tab open,
// nil with no web input on record, and otherwise what is left of webWindowMs since the latest
// web input, from 0 to webWindowMs. It reads the state only; c.mu held.
func (c *Channels) autoIn(now time.Time, a *pluginAuto) *int64 {
	ms := now.UnixMilli()
	local := c.webAt
	if local > ms+slackSkew.Milliseconds() {
		local = 0 // from a clock that was ahead: no use for a countdown
	}
	web := max(local, a.NativeWebAt)
	zero := int64(0)
	if a.SlackAt > 0 && a.SlackAt >= web && max(0, ms-a.SlackAt) < a.SlackWindowMs {
		return &zero
	}
	if !c.openAt(now) {
		return &zero
	}
	if web == 0 {
		return nil
	}
	left := min(max(0, web+a.WebWindowMs-ms), a.WebWindowMs)
	return &left
}

// SetMode changes the mode; it is kept only once it is on disk. Choosing Auto from Leaving is
// a return to the dashboard, so it also sets webAt. While Slack is not connected it changes
// nothing and returns ErrSlackDisconnected.
func (c *Channels) SetMode(mode string) (view, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	s := c.slack(now)
	if !s.connected {
		return c.viewLocked(now, s), ErrSlackDisconnected
	}
	if mode == c.mode {
		return c.viewLocked(now, s), nil
	}
	c.sweep(now)
	if err := c.switchLocked(mode, now); err != nil {
		return c.viewLocked(now, s), err
	}
	return c.viewLocked(now, s), nil
}

// switchLocked writes mode (and, on a return to Auto, webAt) and bumps rev, or rolls both back
// when the write fails; c.mu held.
func (c *Channels) switchLocked(mode string, now time.Time) error {
	oldMode, oldWeb := c.mode, c.webAt
	c.mode = mode
	if mode == ModeAuto && oldMode == ModeLeaving {
		c.webAt = max(c.webAt, now.UnixMilli())
	}
	if err := c.write(now); err != nil {
		c.mode, c.webAt = oldMode, oldWeb
		return err
	}
	c.rev++
	return nil
}

// Heartbeat records that window id is open (or, with gone, closed) and, with active, that a
// person just used it. The file is written when that changes online or webAt; otherwise the
// next refresh carries it. The first active heartbeat in Leaving is the person back on the
// web: it switches to Auto in the same write, whether or not Slack is connected, so Leaving
// does not outlast the person's return and route questions to Slack after a reconnect. Only
// SetMode, the explicit choice, needs Slack connected. Passive and closing heartbeats never
// change the mode.
func (c *Channels) Heartbeat(id string, active, gone bool) view {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.sweep(now)
	c.graceAt = time.Time{} // a real tab reports
	if gone {
		delete(c.windows, id)
	} else {
		if _, ok := c.windows[id]; !ok && len(c.windows) >= maxWindows {
			var oldest string
			for k, at := range c.windows {
				if oldest == "" || at.Before(c.windows[oldest]) {
					oldest = k
				}
			}
			delete(c.windows, oldest)
		}
		c.windows[id] = now
	}
	if active && !gone && c.mode == ModeLeaving {
		if err := c.switchLocked(ModeAuto, now); err != nil {
			c.log.Warn("channels state not written", "error", err)
		}
		return c.viewLocked(now, c.slack(now))
	}
	dirty := c.onlineAt(now) != c.online
	if active && !gone {
		if ms := now.UnixMilli(); ms > c.webAt {
			c.webAt = ms
			dirty = true
		}
	}
	if dirty {
		if err := c.write(now); err != nil {
			c.log.Warn("channels state not written", "error", err)
		}
	}
	return c.viewLocked(now, c.slack(now))
}

// Mode is the current mode.
func (c *Channels) Mode() view {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	return c.viewLocked(now, c.slack(now))
}

// Run writes the state at start and every refreshEvery until ctx ends.
func (c *Channels) Run(ctx context.Context) {
	c.refresh()
	t := time.NewTicker(refreshEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.refresh()
		}
	}
}

var windowID = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

// register serves the mode and heartbeats under /desk-api/channels.
func (c *Channels) register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+platform.Prefix+"channels", func(w http.ResponseWriter, r *http.Request) {
		reply(w, http.StatusOK, c.Mode())
	})
	mux.HandleFunc("POST "+platform.Prefix+"channels/mode", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Mode string `json:"mode"`
		}
		if !readJSON(w, r, &req) {
			return
		}
		if !validMode(req.Mode) {
			reply(w, http.StatusBadRequest, map[string]string{"error": "mode must be auto or leaving"})
			return
		}
		v, err := c.SetMode(req.Mode)
		if errors.Is(err, ErrSlackDisconnected) {
			reply(w, http.StatusConflict, struct {
				view
				Error string `json:"error"`
			}{v, err.Error()})
			return
		}
		if err != nil {
			c.log.Warn("channels mode not saved", "error", err)
			reply(w, http.StatusInternalServerError, map[string]string{"error": "the mode could not be saved"})
			return
		}
		reply(w, http.StatusOK, v)
	})
	mux.HandleFunc("POST "+platform.Prefix+"channels/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     string `json:"id"`
			Active bool   `json:"active"`
			Gone   bool   `json:"gone"`
		}
		if !readJSON(w, r, &req) {
			return
		}
		if !windowID.MatchString(req.ID) {
			reply(w, http.StatusBadRequest, map[string]string{"error": "bad window id"})
			return
		}
		reply(w, http.StatusOK, c.Heartbeat(req.ID, req.Active, req.Gone))
	})
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	platform.WriteJSON(w, code, v) // no-store
}

// readJSON checks a POST comes from the desktop page and decodes its small JSON body into v;
// otherwise it answers and returns false.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := sameOrigin(r); err != nil {
		reply(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		return false
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		reply(w, http.StatusUnsupportedMediaType, map[string]string{"error": "the body must be application/json"})
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		if _, e := dec.Token(); e != io.EOF {
			err = errors.New("one JSON object only")
		}
	}
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			reply(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body too large"})
		} else {
			reply(w, http.StatusBadRequest, map[string]string{"error": "bad JSON body"})
		}
		return false
	}
	return true
}

// sameOrigin lets a change through only from the desktop page itself, as the demos module
// does: CSRFHeader, an Origin that is exactly this site's (plain http only on loopback, for a
// local run), and, where the browser says, a same-origin fetch.
func sameOrigin(r *http.Request) error {
	if r.Header.Get(csrfHeader) != "1" {
		return errors.New("refused: the request does not come from the desktop page")
	}
	host := strings.ToLower(r.Host)
	origin := r.Header.Get("Origin")
	if host == "" || origin == "" || strings.ContainsAny(host, "/@ \t") {
		return errors.New("refused: the request does not say where it comes from")
	}
	if origin != "https://"+host && !(loopback(host) && origin == "http://"+host) {
		return fmt.Errorf("refused: the request comes from another site")
	}
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" {
		return errors.New("refused: the request comes from another site")
	}
	return nil
}

func loopback(hostport string) bool {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}
