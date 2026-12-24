// Package memory is desktop-server's side of the Memory view: browsing the approved shared
// memory and asking one of aoe's agents a question about it.
//
//   - client.go calls the ai-memory service over its socket, with the service's read tools only.
//   - ask.go answers a question. The server picks and reads the approved records itself, then
//     runs the chosen restricted reader once and accepts text answers only.
//   - module.go serves the desktop's calls, /desk-api/memory….
//
// Nothing here can stage, approve, change or publish a record, whatever a prompt says. Work that
// needs more than reading, such as an audit, is a normal aoe session the page starts.
package memory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// DefaultSocket is the ai-memory service's socket (deploy/ai-memory/ai-memory.socket).
const DefaultSocket = "/run/ai-memory.sock"

const (
	maxReply    = 4 << 20
	callTimeout = 90 * time.Second // the service embeds a query in a short-lived worker
)

// readTool is a tool of the ai-memory service that only reads approved records. These are the
// only ones the desktop can call: memory_propose and memory_handoff write, and memory_resume
// returns agents' unreviewed notes.
type readTool string

const (
	toolContext readTool = "memory_context"
	toolRead    readTool = "memory_read"
	toolHistory readTool = "memory_history"
	toolSearch  readTool = "memory_search"
)

func (t readTool) allowed() bool {
	return t == toolContext || t == toolRead || t == toolSearch || t == toolHistory
}

var (
	// ErrOffline is returned when the service is not installed or not running.
	ErrOffline = errors.New("the shared memory service is not running")
	errReply   = errors.New("the shared memory service sent an unexpected answer")
)

// ToolError is a call the service refused, in its own words.
type ToolError struct{ Message string }

func (e *ToolError) Error() string { return e.Message }

// Scope narrows records to a repository (owner/name) and an activity. It guides relevance; it
// is not access control, as the service documents.
type Scope struct {
	Repo string `json:"repo,omitempty"`
	Task string `json:"task,omitempty"`
}

// Catalog lists the approved records of a scope.
type Catalog struct {
	Documents []string          `json:"documents"`
	Versions  map[string]string `json:"versions"`
	Revision  string            `json:"revision"`
	LastSync  string            `json:"last_backup_sync"`
}

// Record is one complete approved record. Version is the service's id for exactly this text.
type Record struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	Text    string `json:"text"`
}

// Passage is a matching part of an approved record.
type Passage struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

// Client reads approved records from the ai-memory service.
type Client struct{ http *http.Client }

// NewClient returns a client of the service listening on socket. It holds no credential: the
// socket's group decides who may connect, and the service alone holds the Qdrant key.
func NewClient(socket string) *Client {
	return &Client{http: &http.Client{
		Timeout: callTimeout,
		Transport: &http.Transport{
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
			DisableKeepAlives:  true,
			DisableCompression: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *Client) call(ctx context.Context, tool readTool, args map[string]string) (string, error) {
	if !tool.allowed() {
		return "", errors.New("not a read tool")
	}
	for k, v := range args {
		if v == "" {
			delete(args, k)
		}
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": string(tool), "arguments": args}})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://ai-memory/", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return "", err
	}
	var reply struct {
		Result *struct {
			Content []struct{ Type, Text string }
			IsError bool
		}
	}
	if resp.StatusCode != http.StatusOK || len(data) > maxReply || json.Unmarshal(data, &reply) != nil ||
		reply.Result == nil || len(reply.Result.Content) != 1 || reply.Result.Content[0].Type != "text" {
		return "", errReply
	}
	text := reply.Result.Content[0].Text
	if reply.Result.IsError {
		return "", &ToolError{Message: text}
	}
	return text, nil
}

// Catalog lists the approved records of a scope.
func (c *Client) Catalog(ctx context.Context, s Scope) (Catalog, error) {
	var out Catalog
	text, err := c.call(ctx, toolContext, map[string]string{"repo": s.Repo, "task": s.Task})
	if err != nil {
		return out, err
	}
	if json.Unmarshal([]byte(text), &out) != nil || out.Revision == "" {
		return Catalog{}, errReply
	}
	return out, nil
}

// Read returns a complete approved record.
func (c *Client) Read(ctx context.Context, path string) (Record, error) {
	text, err := c.call(ctx, toolRead, map[string]string{"path": path})
	if err != nil {
		return Record{}, err
	}
	return Record{Path: path, Version: version(text), Text: text}, nil
}

// Search returns the passages nearest to a query, best first.
func (c *Client) Search(ctx context.Context, query string, s Scope) ([]Passage, error) {
	text, err := c.call(ctx, toolSearch, map[string]string{"query": query, "repo": s.Repo, "task": s.Task})
	if err != nil {
		return nil, err
	}
	var out []Passage
	if json.Unmarshal([]byte(text), &out) != nil {
		return nil, errReply
	}
	return out, nil
}

// version is the service's content version of a record (pointID in cmd/ai-memory), worked out
// from the text itself, so a citation names exactly the text that was read.
func version(text string) string {
	return strings.ToLower(fmt.Sprintf("%x", sha256.Sum256([]byte(text)))[:32])
}
