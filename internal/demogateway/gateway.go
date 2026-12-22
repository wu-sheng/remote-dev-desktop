// Package demogateway publishes web apps that agents run on this machine's loopback as
// demos, each at https://<id>.demo.<site>/ behind the desktop's sign-in, or, for a static
// environment, at https://<environment>.demo.<site>/ (see environments.go).
//
// It has two faces. The control API (ControlHandler), on a private Unix socket, is where
// desktop-server and the MCP tool register, list and revoke demos. The public handler
// (PublicHandler), on a loopback TCP listener that only HAProxy reaches, serves:
//
//   - on the site's own host, GET /demo/<name>/<id> and GET /demo/<name>, which HAProxy
//     forwards after its sign-in with X-Desktop-Verified: 1. They hand the browser a
//     single-use grant and redirect it to the demo's host;
//   - on a demo's host, the grant exchange (ExchangePath), which turns a grant into a
//     host-bound gateway session cookie, and every other request, which needs that session
//     before it is proxied to the app on 127.0.0.1:<port>;
//   - on a loopback host, GET /healthz for HAProxy's probes.
//
// Publications persist until revoked. Visitor grants and sessions live only in memory.
package demogateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultSite is the desktop's public origin.
	DefaultSite = "https://remotedev.ws"
	// VerifiedHeader is set to "1" by HAProxy on the site's own host after its sign-in.
	// It is read there only, never on a demo's host.
	VerifiedHeader = "X-Desktop-Verified"
	// SessionHeader names the aoe session a control call acts for (the MCP tool sends it):
	// a DELETE with it may revoke only that session's demos.
	SessionHeader = "X-Demo-Session"
	// ReservedPrefix is the path prefix on demo hosts that the gateway keeps for itself: it
	// is never proxied.
	ReservedPrefix = "/__demo-gateway/"
	// ExchangePath turns a grant (?grant=) into a gateway session on a demo's host.
	ExchangePath = ReservedPrefix + "exchange"
	// CookieName is the gateway session cookie on demo hosts. __Host-: Secure, Path=/ and
	// no Domain, so only that one host ever gets it.
	CookieName = "__Host-rdd-demo"

	// StatusRunning: the listener pinned at registration is still the one on the port.
	StatusRunning = "running"
	// StatusOffline: it is gone or replaced; the demo serves nothing until registered again.
	StatusOffline = "offline"

	// MaxSessionTTL caps a gateway session: it ends this long after the grant exchange,
	// however much it is used, and so does every stream it opened. Then a page load goes
	// back through the desktop's sign-in, which answers at once while that still holds.
	MaxSessionTTL = 15 * time.Minute

	maxDemos    = 64
	maxGrants   = 1024
	maxSessions = 4096
)

// DefaultReservedPorts are the platform's own loopback ports, never a demo: aoe's dashboard,
// desktop-server, this gateway and HAProxy's test listener.
var DefaultReservedPorts = []int{8080, 8090, 8091, 18443}

// Demo is one published app, as the control API reports it.
type Demo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Port        int    `json:"port"`
	Session     string `json:"session"`
	SessionName string `json:"session_name"`
	Root        string `json:"root"`
	Branch      string `json:"branch"`
	URL         string `json:"url"`
	Status      string `json:"status"`
	// Environment is the static environment the demo serves, at https://<environment>.demo.<site>/;
	// "" for a demo at its own https://<id>.demo.<site>/.
	Environment string `json:"environment,omitempty"`
}

// Options configure a Gateway. Zero values take the defaults.
type Options struct {
	Site          string // the desktop's origin, DefaultSite when empty
	ReservedPorts []int  // ports that can never be a demo, DefaultReservedPorts when nil
	// RootPorts are the ports on which a listener of root's on 127.0.0.1 may be a demo too,
	// such as docker-proxy publishing a container: the operator's DEMO_ROOT_PORTS. None by
	// default. A reserved or privileged port here is an error.
	RootPorts []int
	// StateDir stores publications and environment reservations. Without it, publications
	// are in memory only and static environments are disabled.
	StateDir string
	Prober   Prober // reads this machine's listeners, the /proc one when nil
	UID      int    // the user whose listeners may be demos, os.Getuid() when 0 or less
	Logger   *slog.Logger
	Now      func() time.Time

	GrantTTL   time.Duration // how long a grant is good for, 60s by default
	SessionMax time.Duration // how long a gateway session lasts, MaxSessionTTL by default and at most
}

// Gateway holds the demos and serves both faces.
type Gateway struct {
	siteOrigin string // https://host[:port]
	mainHost   string // host[:port], lower case
	demoSuffix string // ".demo." + mainHost
	reserved   map[int]bool
	rootPorts  map[int]bool
	uid        uint32
	probe      Prober
	bootID     string
	store      *envStore // nil without a StateDir
	log        *slog.Logger
	now        func() time.Time
	grantTTL   time.Duration
	ttl        time.Duration // a session's lifetime

	mu       sync.Mutex
	closed   bool
	seq      uint64
	demos    map[string]*demo
	envs     map[string]*demo // the demo serving each static environment now
	grants   map[[32]byte]*grant
	sessions map[[32]byte]*session
}

type demo struct {
	Demo
	project   string // with Environment, the project it was published for
	origin    string // https://<id or environment>.demo.<site>
	seq       uint64
	pin       Socket // the listener this demo was registered for
	ctx       context.Context
	cancel    context.CancelFunc
	transport *http.Transport
	proxy     *httputil.ReverseProxy
}

type grant struct {
	demoID  string
	next    string // a path on the demo's host, already checked
	expires time.Time
}

type session struct {
	demoID  string
	expires time.Time
}

// New builds a gateway.
func New(o Options) (*Gateway, error) {
	if o.Site == "" {
		o.Site = DefaultSite
	}
	u, err := url.Parse(o.Site)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
		return nil, fmt.Errorf("site %q: want an https origin such as %s", o.Site, DefaultSite)
	}
	host := strings.ToLower(u.Host)
	g := &Gateway{
		siteOrigin: "https://" + host,
		mainHost:   host,
		demoSuffix: ".demo." + host,
		reserved:   map[int]bool{},
		rootPorts:  map[int]bool{},
		probe:      o.Prober,
		log:        o.Logger,
		now:        o.Now,
		grantTTL:   o.GrantTTL,
		ttl:        o.SessionMax,
		demos:      map[string]*demo{},
		envs:       map[string]*demo{},
		grants:     map[[32]byte]*grant{},
		sessions:   map[[32]byte]*session{},
	}
	if o.StateDir != "" {
		if g.store, err = openEnvStore(o.StateDir); err != nil {
			return nil, fmt.Errorf("state directory: %w", err)
		}
	}
	if o.UID <= 0 {
		o.UID = os.Getuid()
	}
	g.uid = uint32(o.UID)
	ports := o.ReservedPorts
	if ports == nil {
		ports = DefaultReservedPorts
	}
	for _, p := range ports {
		g.reserved[p] = true
	}
	for _, p := range o.RootPorts {
		if p < 1024 || p > 65535 || g.reserved[p] {
			return nil, fmt.Errorf("root port %d: want an unprivileged port that is not the platform's own", p)
		}
		g.rootPorts[p] = true
	}
	if g.probe == nil {
		g.probe = SystemProber()
	}
	if g.log == nil {
		g.log = slog.New(slog.DiscardHandler)
	}
	if g.now == nil {
		g.now = time.Now
	}
	if g.grantTTL <= 0 {
		g.grantTTL = time.Minute
	}
	if g.ttl <= 0 || g.ttl > MaxSessionTTL {
		g.ttl = MaxSessionTTL
	}
	if g.store != nil {
		if err := g.restore(); err != nil {
			g.Close()
			return nil, fmt.Errorf("restore publications: %w", err)
		}
	}
	return g, nil
}

// ParseRootPorts reads DEMO_ROOT_PORTS: comma-separated port numbers, blank for none.
func ParseRootPorts(s string) ([]int, error) {
	var out []int
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		p, err := strconv.Atoi(f)
		if err != nil || strings.Trim(f, "0123456789") != "" {
			return nil, fmt.Errorf("DEMO_ROOT_PORTS: %q is not a port number", f)
		}
		out = append(out, p)
	}
	return out, nil
}

// Run prunes expired grants and sessions until ctx ends, then drains every demo, which
// closes the streams still proxied.
func (g *Gateway) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			g.Close()
			return
		case <-t.C:
			g.mu.Lock()
			g.pruneLocked()
			g.mu.Unlock()
		}
	}
}

// Close drains connections without unpublishing sites on disk.
func (g *Gateway) Close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	for _, d := range g.demos {
		g.revokeLocked(d)
	}
}

func (g *Gateway) pruneLocked() {
	now := g.now()
	for k, gr := range g.grants {
		if !now.Before(gr.expires) {
			delete(g.grants, k)
		}
	}
	for k, s := range g.sessions {
		if !now.Before(s.expires) {
			delete(g.sessions, k)
		}
	}
}

// revokeLocked forgets d with its grants and sessions and ends every request proxied to
// it, WebSockets and event streams included.
func (g *Gateway) revokeLocked(d *demo) {
	delete(g.demos, d.ID)
	if d.Environment != "" && g.envs[d.Environment] == d {
		delete(g.envs, d.Environment)
	}
	for k, gr := range g.grants {
		if gr.demoID == d.ID {
			delete(g.grants, k)
		}
	}
	for k, s := range g.sessions {
		if s.demoID == d.ID {
			delete(g.sessions, k)
		}
	}
	d.cancel()
	d.transport.CloseIdleConnections()
}

// registration is a checked POST /demos body.
type registration struct {
	Name, Session, SessionName, Root, Branch string
	// Environment, when set, is the static environment to serve the demo at, and Project the
	// project it is published for, which must be the one the environment is reserved for.
	Environment, Project string
	Port                 int
}

var (
	// errConflict marks registration refusals the control API reports as 409.
	errConflict = errors.New("conflict")
	errClosed   = errors.New("the gateway is shutting down")
)

type conflictError struct{ msg string }

func (e conflictError) Error() string { return e.msg }
func (e conflictError) Is(t error) bool {
	return t == errConflict
}

// register publishes r, or returns the demo already published for it. created is false
// for that idempotent case.
//
// A demo at its own id host is one per name, session and worktree: one whose listener is
// gone is replaced (it could serve nothing), one still running on another listener is a
// conflict. A static environment has one demo at a time, and only the project it is
// reserved for may publish it (the first to publish it reserves it): the same publication
// again is the same demo, one whose listener is gone is replaced from any session or worktree
// of the project and on any port, and one still running is a conflict. A listener another
// demo publishes already is a conflict whichever kind either demo is, so a demo of one kind is
// never handed back for the other.
func (g *Gateway) register(r registration, resumeID string, inode uint64) (out Demo, created bool, err error) {
	pin, err := g.checkTarget(r.Port)
	if err != nil {
		return Demo{}, false, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return Demo{}, false, errClosed
	}
	// Managed apps can reconnect their own socket, but can never undo an unpublish.
	if resumeID != "" {
		d := g.demos[resumeID]
		if d == nil || d.Name != r.Name || d.Session != r.Session || d.Root != r.Root ||
			d.Port != r.Port || d.Environment != r.Environment || d.project != r.Project || pin.Inode != inode {
			return Demo{}, false, conflictError{"publication or listener no longer matches"}
		}
	}
	claim := false
	if r.Environment != "" {
		if claim, err = g.checkReservationLocked(r); err != nil {
			return Demo{}, false, err
		}
	}
	var stale *demo
	for _, d := range g.demos {
		// mine: d is the demo r would be, or replace.
		mine := d.Environment == r.Environment && (r.Environment != "" || d.Name == r.Name && d.Session == r.Session && d.Root == r.Root)
		identical := mine && d.Name == r.Name && d.Session == r.Session && d.Root == r.Root && d.project == r.Project
		switch {
		case identical && d.Port == r.Port && d.pin == pin:
			if d.SessionName != r.SessionName || d.Branch != r.Branch {
				next := *d
				next.SessionName, next.Branch = r.SessionName, r.Branch
				if err := g.saveLocked(d, &next); err != nil {
					return Demo{}, false, err
				}
				d.SessionName, d.Branch = r.SessionName, r.Branch
			}
			return g.snapshot(d, StatusRunning), false, nil
		case mine && g.listening(d.Port, d.pin):
			if r.Environment != "" {
				return Demo{}, false, conflictError{fmt.Sprintf("environment %s is served by demo %s (%s) on port %d, whose app "+
					"still listens; unpublish it first", r.Environment, d.ID, d.Name, d.Port)}
			}
			return Demo{}, false, conflictError{fmt.Sprintf("demo %s already publishes %s for this session and worktree on port %d; delete it first",
				d.ID, d.Name, d.Port)}
		case mine:
			stale = d
		case d.Port == r.Port && d.pin == pin:
			return Demo{}, false, conflictError{fmt.Sprintf("port %d is already published as demo %s (%s)", r.Port, d.ID, d.Name)}
		}
	}
	if len(g.demos) >= maxDemos && stale == nil {
		return Demo{}, false, conflictError{fmt.Sprintf("%d demos are published, the most there can be; delete one first", maxDemos)}
	}
	if claim {
		res, err := g.store.reserve(r.Environment, r.Project, g.now())
		if err != nil {
			return Demo{}, false, err
		}
		if res.Project != r.Project {
			return Demo{}, false, reservedConflict(res)
		}
		g.log.Info("environment reserved", "environment", r.Environment)
	}
	id := g.newIDLocked()
	// Reconnecting the same publication preserves the URL. Revoke all visitor
	// credentials and streams for the old socket before serving its replacement.
	if stale != nil && stale.Name == r.Name && stale.Session == r.Session && stale.Root == r.Root && stale.Port == r.Port {
		id = stale.ID
	}
	d := g.makeDemo(id, r, pin)
	if err := g.saveLocked(stale, d); err != nil {
		d.cancel()
		d.transport.CloseIdleConnections()
		return Demo{}, false, err
	}
	if stale != nil {
		g.revokeLocked(stale)
		g.log.Info("demo replaced", "demo", stale.ID, "name", stale.Name)
	}
	g.attach(d)
	g.log.Info("demo published", "demo", id, "name", r.Name, "port", r.Port, "session", r.Session, "environment", r.Environment)
	return g.snapshot(d, StatusRunning), stale == nil || stale.ID != id, nil
}

func (g *Gateway) makeDemo(id string, r registration, pin Socket) *demo {
	label := id
	if r.Environment != "" {
		label = r.Environment
	}
	ctx, cancel := context.WithCancel(context.Background())
	g.seq++
	d := &demo{
		Demo: Demo{ID: id, Name: r.Name, Port: r.Port, Session: r.Session, SessionName: r.SessionName,
			Root: r.Root, Branch: r.Branch, URL: g.siteOrigin + "/demo/" + r.Name + "/" + id, Environment: r.Environment},
		project: r.Project, origin: g.hostOrigin(label),
		seq: g.seq, pin: pin, ctx: ctx, cancel: cancel,
	}
	g.buildProxy(d)
	return d
}

func (g *Gateway) attach(d *demo) {
	g.demos[d.ID] = d
	if d.Environment != "" {
		g.envs[d.Environment] = d
	}
}

// checkReservationLocked checks that r's project may publish r's environment. claim is true
// while the environment is not reserved yet: register reserves it for r's project then. A
// reservation that cannot be read refuses the environment.
func (g *Gateway) checkReservationLocked(r registration) (claim bool, err error) {
	if g.store == nil {
		return false, storeError{"this demo gateway keeps no environment reservations (it runs without a state directory), " +
			"so no environment can be published"}
	}
	res, ok, err := g.store.get(r.Environment)
	if err != nil {
		return false, err
	}
	if ok && res.Project != r.Project {
		return false, reservedConflict(res)
	}
	return !ok, nil
}

func reservedConflict(res reservation) error {
	return conflictError{fmt.Sprintf("environment %s is reserved for another project on this machine (since %s); "+
		"choose another environment for this one", res.Environment, res.ReservedAt.Format("2006-01-02"))}
}

// unregister revokes demo id. With owner set, only a demo of that session.
func (g *Gateway) unregister(id, owner string) (found, allowed bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	d := g.demos[id]
	if d == nil {
		return false, false, nil
	}
	if owner != "" && owner != d.Session {
		return true, false, nil
	}
	if err := g.saveLocked(d, nil); err != nil {
		return true, true, err
	}
	g.revokeLocked(d)
	g.log.Info("demo revoked", "demo", id, "name", d.Name)
	return true, true, nil
}

// list reports every demo, the oldest first, each with its listener checked now.
func (g *Gateway) list() []Demo {
	g.mu.Lock()
	ds := make([]*demo, 0, len(g.demos))
	for _, d := range g.demos {
		ds = append(ds, d)
	}
	g.mu.Unlock()
	sort.Slice(ds, func(i, j int) bool { return ds[i].seq < ds[j].seq })
	out := make([]Demo, 0, len(ds))
	for _, d := range ds {
		out = append(out, g.status(d))
	}
	return out
}

// status is d's public view with its listener checked now.
func (g *Gateway) status(d *demo) Demo {
	st := StatusOffline
	if g.listening(d.Port, d.pin) {
		st = StatusRunning
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.snapshot(d, st)
}

func (g *Gateway) snapshot(d *demo, status string) Demo {
	out := d.Demo
	out.Status = status
	return out
}

// lookup is the demo with id, or nil.
func (g *Gateway) lookup(id string) *demo {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.demos[id]
}

// hostOrigin is the origin of the demo host with label: a demo's id, or a static environment.
func (g *Gateway) hostOrigin(label string) string { return "https://" + label + g.demoSuffix }

// atHostLocked is the demo the host with label serves now, or nil: for an id, that demo if it
// is not a static environment's (an environment's demo has its environment's host only); for
// an environment, the demo serving it.
func (g *Gateway) atHostLocked(label string) *demo {
	if idPattern.MatchString(label) {
		if d := g.demos[label]; d != nil && d.Environment == "" {
			return d
		}
		return nil
	}
	return g.envs[label]
}

// atHost is atHostLocked, locking.
func (g *Gateway) atHost(label string) *demo {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.atHostLocked(label)
}

// validEnvironment: one DNS label, lowercase, that cannot be mistaken for a demo's random id.
func validEnvironment(s string) bool { return namePattern.MatchString(s) && !idPattern.MatchString(s) }

var (
	namePattern    = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	idPattern      = regexp.MustCompile(`^[a-z2-7]{16}$`)
	sessionPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)
	idEncoding     = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)
)

// newIDLocked is a fresh demo id: 16 characters of lowercase base32 (80 random bits), a
// DNS label on its own.
func (g *Gateway) newIDLocked() string {
	for {
		var b [10]byte
		_, _ = rand.Read(b[:])
		id := idEncoding.EncodeToString(b[:])
		if g.demos[id] == nil {
			return id
		}
	}
}

// newToken is a fresh secret for a grant or session (256 random bits) and the key it is
// kept under: its SHA-256, so a lookup never compares the secret itself.
func newToken() (string, [32]byte) {
	var b [32]byte
	_, _ = rand.Read(b[:])
	t := base64.RawURLEncoding.EncodeToString(b[:])
	return t, sha256.Sum256([]byte(t))
}

// tokenKey is the key of a presented token, false when it cannot be one of ours.
func tokenKey(t string) ([32]byte, bool) {
	if len(t) != 43 {
		return [32]byte{}, false
	}
	if _, err := base64.RawURLEncoding.DecodeString(t); err != nil {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(t)), true
}
