// Package transfers is desktop-server's side of file transfers: moving files between the
// browser and the agents' sessions. The files service is a separate process that keeps the
// files under ~/.local/share/remote-dev-desktop/transfers and listens on a private Unix
// socket ($XDG_RUNTIME_DIR/remote-dev-desktop/files.sock). desktop-server reaches it in two
// ways:
//
//   - module.go proxies the desktop's calls, /desk-api/transfers…, to the socket, streaming,
//     after checking every path, query and header (the browser never names a session or a path
//     on this machine).
//   - tools.go serves the file_* MCP tools beside code_view_link. They call the socket's
//     private agent API, /control/transfers…, always for the agent's own AoE session, which
//     is checked against aoe's records on every call.
package transfers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

// Paths of the files service.
const (
	// WebPrefix is the desktop's API, proxied as it is.
	WebPrefix = "/desk-api/transfers"
	// ControlPrefix is the agents' private API; only the MCP tools call it.
	ControlPrefix = "/control/transfers"
	// SessionHeader names the AoE session an agent's call is made for (only on ControlPrefix).
	SessionHeader = "X-File-Session"
	// CSRFHeader must be on every change the desktop makes, as for Published Sites.
	CSRFHeader = platform.CSRFHeader
)

// Limits of the tools and the client.
const (
	maxBody       = 1 << 20 // a JSON response
	maxTransfers  = 500     // transfers read from one list
	maxMessage    = 300     // characters of a service error kept
	callTimeout   = 15 * time.Second
	maxUploadFile = 200 // files an upload or download request may name at most
	maxNormalTTL  = 336 // hours
	maxSecretTTL  = 24  // hours, for a sensitive transfer
)

// File is one file of a transfer.
type File struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Transfer is a transfer as the files service reports it. Directory is only in the agent API's
// answers: the managed directory the files are in.
type Transfer struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Kind         string   `json:"kind"`   // mount, upload or download
	Access       string   `json:"access"` // upload, download or both
	Sensitive    bool     `json:"sensitive"`
	Status       string   `json:"status"` // active, completed, unmounted; staging (agent API only)
	CreatedAt    int64    `json:"created_at"`
	PublishedAt  int64    `json:"published_at,omitempty"`
	ExpiresAt    int64    `json:"expires_at"`
	SessionID    string   `json:"session_id,omitempty"`
	SessionTitle string   `json:"session_title,omitempty"`
	Message      string   `json:"message,omitempty"`
	MinFiles     int      `json:"min_files,omitempty"`
	MaxFiles     int      `json:"max_files,omitempty"`
	Extensions   []string `json:"extensions,omitempty"`
	Files        []File   `json:"files"`
	Directory    string   `json:"directory,omitempty"`
}

// Create is what creating a transfer sends. SessionTitle is only sent on the agent API; the
// session itself is the SessionHeader, never a field.
type Create struct {
	Title        string   `json:"title"`
	Kind         string   `json:"kind"`
	Access       string   `json:"access"`
	Sensitive    bool     `json:"sensitive,omitempty"`
	Message      string   `json:"message,omitempty"`
	MinFiles     int      `json:"min_files,omitempty"`
	MaxFiles     int      `json:"max_files,omitempty"`
	Extensions   []string `json:"extensions,omitempty"`
	TTLHours     int      `json:"ttl_hours,omitempty"`
	SessionTitle string   `json:"session_title,omitempty"`
}

var (
	// ErrOffline is returned when the socket is missing or nothing listens on it.
	ErrOffline = errors.New("the file transfer service is not running")
	// ErrNotFound is returned when the service has no such transfer (for this session).
	ErrNotFound = errors.New("no such transfer")
)

// ServiceError is a call the files service answered with an error.
type ServiceError struct {
	Status  int
	Message string // the service's own words, sanitized and bounded
}

func (e *ServiceError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("the file transfer service answered HTTP %d", e.Status)
	}
	return fmt.Sprintf("the file transfer service answered HTTP %d: %s", e.Status, e.Message)
}

// idPattern is a transfer id: 32 random lowercase hex digits.
var idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func validID(id string) bool { return idPattern.MatchString(id) }

// validName: a file name of a transfer's flat set. One path element of valid UTF-8, at most 255
// bytes, without slashes, backslashes, control or format characters, not "." or "..", not
// starting or ending with a space, and never Git's own data.
func validName(n string) bool {
	if n == "" || len(n) > 255 || n == "." || n == ".." || !utf8.ValidString(n) {
		return false
	}
	if strings.TrimSpace(n) != n || strings.EqualFold(n, ".git") {
		return false
	}
	for _, r := range n {
		if r == '/' || r == '\\' || r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) ||
			r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

// escapeComponent escapes s as JavaScript's encodeURIComponent does: everything but
// A-Z a-z 0-9 - _ . ! ~ * ' ( ) is percent-encoded, byte by byte.
func escapeComponent(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// DefaultSocket is the files service's socket: $XDG_RUNTIME_DIR/remote-dev-desktop/files.sock,
// or under /run/user/<uid> when the variable is not set (some agents start MCP servers with a
// trimmed environment).
func DefaultSocket() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" || !filepath.IsAbs(dir) {
		dir = filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
	}
	return filepath.Join(dir, "remote-dev-desktop", "files.sock")
}

// newTransport dials only the socket, after checking it is this user's (checkSocket).
func newTransport(socket string, headerTimeout time.Duration) *http.Transport {
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if err := checkSocket(socket); err != nil {
				return nil, err
			}
			var d net.Dialer
			c, err := d.DialContext(ctx, "unix", socket)
			if err != nil && isOffline(err) {
				return nil, ErrOffline
			}
			return c, err
		},
		DisableKeepAlives:      true,
		DisableCompression:     true,
		ResponseHeaderTimeout:  headerTimeout,
		MaxResponseHeaderBytes: 64 << 10,
	}
}

// Client calls the files service's agent API over its Unix socket.
type Client struct {
	socket string
	http   *http.Client
}

// NewClient returns a client of the files service listening on socket.
func NewClient(socket string) *Client {
	return &Client{socket: socket, http: &http.Client{
		Transport:     newTransport(socket, 2*time.Minute),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Socket is the socket's path.
func (c *Client) Socket() string { return c.socket }

// List returns the session's transfers.
func (c *Client) List(ctx context.Context, session string) ([]Transfer, error) {
	var v struct {
		Transfers []Transfer `json:"transfers"`
	}
	if err := c.call(ctx, http.MethodGet, ControlPrefix, session, nil, &v); err != nil {
		return nil, err
	}
	if len(v.Transfers) > maxTransfers {
		v.Transfers = v.Transfers[:maxTransfers]
	}
	out := v.Transfers[:0]
	for _, t := range v.Transfers {
		if validID(t.ID) {
			out = append(out, t)
		}
	}
	return out, nil
}

// Get returns one of the session's transfers.
func (c *Client) Get(ctx context.Context, session, id string) (Transfer, error) {
	return c.transfer(ctx, http.MethodGet, id, "", session, nil)
}

// Create makes a transfer for the session.
func (c *Client) Create(ctx context.Context, session string, cr Create) (Transfer, error) {
	var t Transfer
	if err := c.call(ctx, http.MethodPost, ControlPrefix, session, cr, &t); err != nil {
		return Transfer{}, err
	}
	if !validID(t.ID) {
		return Transfer{}, errors.New("the file transfer service answered with something other than a transfer")
	}
	return t, nil
}

// Mount mounts an unmounted transfer again; the service gives it a new id.
func (c *Client) Mount(ctx context.Context, session, id string) (Transfer, error) {
	return c.transfer(ctx, http.MethodPost, id, "/mount", session, nil)
}

// Unmount ends a mount's access from the browser.
func (c *Client) Unmount(ctx context.Context, session, id string) (Transfer, error) {
	return c.transfer(ctx, http.MethodPost, id, "/unmount", session, nil)
}

// Complete publishes a staged download.
func (c *Client) Complete(ctx context.Context, session, id string) (Transfer, error) {
	return c.transfer(ctx, http.MethodPost, id, "/complete", session, nil)
}

// Cancel deletes a transfer and its files.
func (c *Client) Cancel(ctx context.Context, session, id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	return c.call(ctx, http.MethodDelete, ControlPrefix+"/"+id, session, nil, nil)
}

// PutFile streams size bytes of body into a staged transfer as name.
func (c *Client) PutFile(ctx context.Context, session, id, name string, body io.Reader, size int64) (Transfer, error) {
	if !validID(id) {
		return Transfer{}, ErrNotFound
	}
	if !validName(name) {
		return Transfer{}, fmt.Errorf("%q is not a file name a transfer can hold", clean(name))
	}
	return c.transfer(ctx, http.MethodPut, id, "/files/"+escapeComponent(name), session, &rawBody{r: body, n: size})
}

type rawBody struct {
	r io.Reader
	n int64
}

func (c *Client) transfer(ctx context.Context, method, id, suffix, session string, body any) (Transfer, error) {
	if !validID(id) {
		return Transfer{}, ErrNotFound
	}
	var t Transfer
	if err := c.call(ctx, method, ControlPrefix+"/"+id+suffix, session, body, &t); err != nil {
		return Transfer{}, err
	}
	if !validID(t.ID) {
		return Transfer{}, errors.New("the file transfer service answered with something other than a transfer")
	}
	return t, nil
}

// call makes one agent API call. session must be a session's id; it goes only in the header.
func (c *Client) call(ctx context.Context, method, path, session string, body any, out any) error {
	if session == "" || strings.ContainsAny(session, "\r\n") {
		return errors.New("no AoE session to make the call for")
	}
	var rd io.Reader
	length := int64(0)
	ctype := ""
	switch b := body.(type) {
	case nil:
	case *rawBody:
		rd, length, ctype = b.r, b.n, "application/octet-stream"
		if length == 0 {
			rd = http.NoBody
		}
	default:
		j, err := json.Marshal(b)
		if err != nil {
			return err
		}
		rd, length, ctype = bytes.NewReader(j), int64(len(j)), "application/json"
	}
	cctx := ctx
	if _, raw := body.(*rawBody); !raw {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, callTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(cctx, method, "http://files"+path, rd)
	if err != nil {
		return errors.New("the call cannot be made")
	}
	req.ContentLength = length
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set(SessionHeader, session)
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, ErrOffline) {
			return ErrOffline
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("the file transfer service did not answer in time")
		}
		// The error would quote the request's URL, with a file's name: say only what failed.
		var se *socketError
		if errors.As(err, &se) {
			return se
		}
		return errors.New("the call to the file transfer service failed")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(data) > maxBody {
		return errors.New("the file transfer service's answer could not be read")
	}
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return serviceError(resp.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errors.New("the file transfer service answered with something unexpected")
	}
	return nil
}

func serviceError(status int, body []byte) error {
	var v struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &v)
	return &ServiceError{Status: status, Message: clean(v.Error)}
}

// socketError is a socket that is there but is not the service's (checkSocket).
type socketError struct{ msg string }

func (e *socketError) Error() string { return e.msg }

// clean makes text from elsewhere safe to show: printable, one line, bounded.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxMessage {
		s = string([]rune(s)[:maxMessage]) + "…"
	}
	return s
}
