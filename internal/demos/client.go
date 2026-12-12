// Package demos is the desktop's Published Sites: web apps running on this machine's loopback
// that agents published through the demo gateway, each at an https link of its own. Visitors
// sign in to the desktop first; the app keeps its own login behind that.
//
// The gateway is a separate service. desktop-server and the agents' MCP tools reach it only
// through its private control socket ($XDG_RUNTIME_DIR/remote-dev-desktop/demo.sock), with the
// calls of client.go. The desktop's Published Sites menu lists the demos and unpublishes them
// (module.go); agents publish, list and unpublish their own session's demos (tools.go). Nothing
// is published from the browser.
package demos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Demo is a published demo as the gateway reports it.
type Demo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Port        int    `json:"port"`
	Session     string `json:"session"`
	SessionName string `json:"session_name"`
	Root        string `json:"root"`
	Branch      string `json:"branch"`
	URL         string `json:"url"`
	Status      string `json:"status"` // "running" or "offline"
	// Environment is the static environment the demo serves, "" for one at its own id's host.
	Environment string `json:"environment,omitempty"`
}

// PublishRequest is what publishing a demo sends the gateway. Environment and Project are
// left out for a demo at its own id's host, so a gateway without static environments takes it
// as before.
type PublishRequest struct {
	Name        string `json:"name"`
	Port        int    `json:"port"`
	Session     string `json:"session"`
	SessionName string `json:"session_name"`
	Root        string `json:"root"`
	Branch      string `json:"branch"`
	Environment string `json:"environment,omitempty"`
	Project     string `json:"project,omitempty"` // with Environment: the project it is reserved for
}

var (
	// ErrOffline is returned when the gateway's socket is missing or nothing listens on it.
	ErrOffline = errors.New("the demo gateway is not running")
	// ErrNotFound is returned when the gateway has no demo with the id.
	ErrNotFound = errors.New("no such published demo")
)

// GatewayError is a call the gateway answered with an error.
type GatewayError struct {
	Status  int
	Message string // the gateway's own words, sanitized and bounded
}

func (e *GatewayError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("the demo gateway answered HTTP %d", e.Status)
	}
	return fmt.Sprintf("the demo gateway answered HTTP %d: %s", e.Status, e.Message)
}

const (
	maxBody     = 1 << 20 // a gateway response
	maxDemos    = 500     // demos read from one list
	maxMessage  = 300     // characters of a gateway error kept
	callTimeout = 15 * time.Second
	// SessionHeader names the AoE session an agent's call is made for; the gateway lets a
	// session unpublish only its own demos. The desktop, whose owner may unpublish any demo,
	// leaves it out.
	SessionHeader = "X-Demo-Session"
)

// labelPattern is one label of a DNS name: lowercase letters, digits and inner hyphens, at
// most 63.
var labelPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// idPattern is a demo id, an opaque DNS label; namePattern is a demo name, a slug that is a
// DNS label too.
var idPattern, namePattern = labelPattern, labelPattern

// randomIDPattern is the shape of the gateway's random demo ids, which no environment may take.
var randomIDPattern = regexp.MustCompile(`^[a-z2-7]{16}$`)

func validID(id string) bool { return idPattern.MatchString(id) }

// validEnvironment: a static environment's name, one lowercase DNS label that cannot be
// mistaken for a random demo id.
func validEnvironment(s string) bool {
	return labelPattern.MatchString(s) && !randomIDPattern.MatchString(s)
}

// DefaultSocket is the gateway's control socket: $XDG_RUNTIME_DIR/remote-dev-desktop/demo.sock,
// or under /run/user/<uid> when the variable is not set (some agents start MCP servers with a
// trimmed environment).
func DefaultSocket() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" || !filepath.IsAbs(dir) {
		dir = filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
	}
	return filepath.Join(dir, "remote-dev-desktop", "demo.sock")
}

// Client calls the gateway's control API over its Unix socket.
type Client struct {
	socket string
	http   *http.Client
}

// NewClient returns a client of the gateway listening on socket.
func NewClient(socket string) *Client {
	c := &Client{socket: socket}
	c.http = &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", c.socket)
			},
			DisableKeepAlives:      true,
			ResponseHeaderTimeout:  callTimeout,
			MaxResponseHeaderBytes: 64 << 10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c
}

// Socket is the control socket's path.
func (c *Client) Socket() string { return c.socket }

// List returns every published demo.
func (c *Client) List(ctx context.Context) ([]Demo, error) {
	status, body, err := c.do(ctx, http.MethodGet, "/demos", nil, "")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, gatewayError(status, body)
	}
	var v struct {
		Demos []Demo `json:"demos"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, errors.New("the demo gateway answered with something other than a demo list")
	}
	if len(v.Demos) > maxDemos {
		v.Demos = v.Demos[:maxDemos]
	}
	return v.Demos, nil
}

// Publish publishes a demo and returns it as the gateway made it.
func (c *Client) Publish(ctx context.Context, p PublishRequest) (Demo, error) {
	status, body, err := c.do(ctx, http.MethodPost, "/demos", p, "")
	if err != nil {
		return Demo{}, err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return Demo{}, gatewayError(status, body)
	}
	var d Demo
	if err := json.Unmarshal(body, &d); err != nil || !validID(d.ID) {
		return Demo{}, errors.New("the demo gateway answered with something other than a demo")
	}
	return d, nil
}

// Unpublish ends a demo's public access. session names the AoE session an agent unpublishes
// for; the desktop passes "".
func (c *Client) Unpublish(ctx context.Context, id, session string) error {
	if !validID(id) {
		return ErrNotFound
	}
	status, body, err := c.do(ctx, http.MethodDelete, "/demos/"+id, nil, session)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusNoContent, http.StatusOK:
		return nil
	case http.StatusNotFound:
		return ErrNotFound
	}
	return gatewayError(status, body)
}

func (c *Client) do(ctx context.Context, method, path string, body any, session string) (int, []byte, error) {
	if err := checkSocket(c.socket); err != nil {
		return 0, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://demo-gateway"+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if session != "" {
		req.Header.Set(SessionHeader, session)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		switch {
		case isOffline(err):
			return 0, nil, ErrOffline
		case errors.Is(err, context.DeadlineExceeded):
			return 0, nil, errors.New("the demo gateway did not answer in time")
		}
		return 0, nil, errors.New("the demo gateway could not be reached")
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return 0, nil, errors.New("the demo gateway's answer could not be read")
	}
	if len(b) > maxBody {
		return 0, nil, errors.New("the demo gateway's answer is too large")
	}
	return resp.StatusCode, b, nil
}

// gatewayError keeps what the gateway said went wrong: its {"error": …} or its text, without
// control characters and bounded.
func gatewayError(status int, body []byte) error {
	var v struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	msg := strings.TrimSpace(string(body))
	if json.Unmarshal(body, &v) == nil {
		msg = v.Error
		if msg == "" {
			msg = v.Message
		}
	}
	if status == http.StatusNotFound && msg == "" {
		return ErrNotFound
	}
	return &GatewayError{Status: status, Message: clean(msg)}
}

// clean makes text from the gateway safe to show: one line, printable, bounded.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxMessage {
		s = string(r[:maxMessage-1]) + "…"
	}
	return s
}

// httpsURL parses an https URL without credentials, query or fragment; a bare "?" or "#",
// which url.Parse would drop, counts as one too.
func httpsURL(raw string) (*url.URL, bool) {
	if strings.ContainsAny(raw, "?#") {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" {
		return nil, false
	}
	return u, true
}

// directURL turns the link the gateway gives a demo, https://<host>[:port]/demo/<name>/<id>
// (with a trailing slash or not), into the demo's own origin, https://<id>.demo.<host>[:port]/,
// the host the gateway serves it on. The gateway's link must be https without credentials,
// query or fragment, its path exactly this demo's name and id, and its host a DNS name. With a
// site (the MCP server's public URL), the link's host and port must be the site's, and the site
// an origin without a path. The gateway's link stays its signed-in entry: a demo host without a
// gateway session sends the browser there, through the desktop's sign-in, and back.
func directURL(raw, site, name, id string) (string, bool) {
	return hostURL(raw, site, name, id, id)
}

// demoURL is d's own origin: its environment's, https://<environment>.demo.<host>[:port]/, for
// a static environment, else its id's (directURL). The gateway serves an environment's demo at
// that host only.
func demoURL(d Demo, site string) (string, bool) {
	if d.Environment == "" {
		return directURL(d.URL, site, d.Name, d.ID)
	}
	if !validEnvironment(d.Environment) {
		return "", false
	}
	return hostURL(d.URL, site, d.Name, d.ID, d.Environment)
}

// hostURL checks the gateway's link raw as directURL does and returns the origin of the demo
// host with label: the demo's id, or its environment.
func hostURL(raw, site, name, id, label string) (string, bool) {
	u, ok := httpsURL(raw)
	if !ok || !validID(id) || !namePattern.MatchString(name) || !labelPattern.MatchString(label) {
		return "", false
	}
	if p, want := u.EscapedPath(), "/demo/"+name+"/"+id; p != want && p != want+"/" {
		return "", false
	}
	host, port, ok := httpsAuthority(u)
	if !ok {
		return "", false
	}
	if site != "" {
		s, ok := httpsURL(site)
		if !ok || (s.Path != "" && s.Path != "/") {
			return "", false
		}
		if sh, sp, ok := httpsAuthority(s); !ok || sh != host || sp != port {
			return "", false
		}
	}
	host = label + ".demo." + host
	if len(host) > 253 {
		return "", false
	}
	return "https://" + host + port + "/", true
}

// httpsAuthority is u's host, a DNS name in lower case (not an IP address), and its port as
// ":<port>", "" for https's own 443: a port from 1 to 65535, written plainly.
func httpsAuthority(u *url.URL) (host, port string, ok bool) {
	h, p := u.Hostname(), u.Port()
	want := h
	if p != "" {
		want += ":" + p
	}
	if h == "" || u.Host != want || net.ParseIP(h) != nil {
		return "", "", false
	}
	h = strings.ToLower(h)
	for _, l := range strings.Split(h, ".") {
		if !labelPattern.MatchString(l) {
			return "", "", false
		}
	}
	if p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != p {
			return "", "", false
		}
		if n != 443 {
			port = ":" + p
		}
	}
	return h, port, true
}
