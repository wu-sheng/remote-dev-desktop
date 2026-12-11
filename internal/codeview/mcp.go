package codeview

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// The code_view_link MCP server: `desktop-server mcp https://<site>` speaks MCP over stdio
// (newline-delimited JSON-RPC 2.0). aoe registers it once for every agent; each agent starts
// its own copy, which registers roots in the same registry the server reads and answers with
// a complete link to the code view.

// MCPOptions configures the MCP server.
type MCPOptions struct {
	Home      string
	AOEConfig string
	StateDir  string
	PublicURL string // the site's address, e.g. https://remotedev.ws
	Session   string // the aoe session served; "" to find it from the environment
	Cwd       string // what a relative root is relative to; "" for the working directory
	Version   string
	Now       func() time.Time
}

// mcpVersions are the MCP protocol versions this server speaks; the tools part is the same in all.
var mcpVersions = map[string]bool{"2024-11-05": true, "2025-03-26": true, "2025-06-18": true, "2025-11-25": true}

const mcpLatest = "2025-06-18"

const toolName = "code_view_link"

var toolDescription = "Get a link to read code in the remote development desktop's code view: a complete https URL " +
	"for a worktree or project directory, optionally at a file and line. The view is read-only and shows the files as " +
	"they are on disk now, uncommitted and new files included. Each worktree has its own stable link; a directory " +
	"inside a worktree resolves to the worktree. " +
	"Call it without waiting to be asked whenever you begin work in, switch to, or report progress on a checkout other " +
	"than the directory this session was launched in, such as a Git worktree you created or another clone. Set root to " +
	"the root of the working tree you are actually using: for a linked Git worktree, the worktree's own directory (what " +
	"`git rev-parse --show-toplevel` prints inside it), not the main repository's top level or the launch directory. " +
	"The call lists that checkout with this session in the desktop's File Workspaces menu, which otherwise shows only " +
	"the launch directory. Link only checkouts you work in; do not search for others. When you report on the checkout, " +
	"include the URL this call returned. Calling again for the same checkout returns the same link. When the user asks " +
	"for a link to code, post the URL in your reply."

// mcpInstructions is what initialize tells the agent about the server as a whole.
var mcpInstructions = "This server links code on this machine to the remote development desktop's code view. " +
	"Whenever you begin work in, switch to, or report progress on a checkout other than the directory this session " +
	"was launched in (such as a Git worktree you created, or another clone), call " + toolName + " with root set to " +
	"that checkout's root, without waiting to be asked. Use the working tree you are actually using: for a linked Git " +
	"worktree, the worktree's own directory (what `git rev-parse --show-toplevel` prints inside it), not the main " +
	"repository's top level or the launch directory. Until you do, the desktop lists only the launch directory for this " +
	"session. Link only checkouts you work in; do not search for others. When you report on the checkout, include the " +
	"URL the call returned. Also use " + toolName + " to give the user a link to code (a worktree, a file, a line) " +
	"and post the link it returns."

var toolSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"root": map[string]any{"type": "string", "description": "The worktree or project directory: an absolute path " +
			"(or relative to the current directory), or the id of a root from an earlier link."},
		"file": map[string]any{"type": "string", "description": "Optional: a file or directory in root, relative to " +
			"root or absolute."},
		"line": map[string]any{"type": "integer", "minimum": 1, "description": "Optional: a 1-based line number in file."},
	},
	"required":             []string{"root"},
	"additionalProperties": false,
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type mcpServer struct {
	svc     *service
	public  string
	session string
	cwd     string
	version string
}

// ServeMCP answers MCP requests from in on out until in ends or ctx is done.
func ServeMCP(ctx context.Context, in io.Reader, out io.Writer, opt MCPOptions) error {
	public, err := checkPublicURL(opt.PublicURL)
	if err != nil {
		return err
	}
	if opt.Cwd == "" {
		opt.Cwd, _ = os.Getwd()
	}
	if opt.Session == "" {
		opt.Session = callerSession(os.Getenv)
	}
	s := &mcpServer{
		svc:     newService(opt.Home, opt.AOEConfig, opt.StateDir, opt.Now),
		public:  public,
		session: opt.Session,
		cwd:     opt.Cwd,
		version: opt.Version,
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	w := bufio.NewWriter(out)
	for sc.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if reply := s.handleLine(line); reply != nil {
			b, err := json.Marshal(reply)
			if err != nil {
				return err
			}
			if _, err := w.Write(append(b, '\n')); err != nil {
				return err
			}
			if err := w.Flush(); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}

// handleLine answers one message or batch; nil when nothing is to be sent back.
func (s *mcpServer) handleLine(line []byte) any {
	if line[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(line, &batch); err != nil || len(batch) == 0 {
			return rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}}
		}
		var out []rpcResponse
		for _, m := range batch {
			if r := s.handle(m); r != nil {
				out = append(out, *r)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	if r := s.handle(line); r != nil {
		return *r
	}
	return nil
}

func (s *mcpServer) handle(raw []byte) *rpcResponse {
	var m rpcMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return &rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}}
	}
	isRequest := len(m.ID) > 0 && string(m.ID) != "null"
	if !isRequest {
		return nil // a notification (initialized, cancelled) or a response: nothing to answer
	}
	reply := &rpcResponse{JSONRPC: "2.0", ID: m.ID}
	if m.JSONRPC != "2.0" || m.Method == "" {
		reply.Error = &rpcError{-32600, "invalid request"}
		return reply
	}
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		version := mcpLatest
		if mcpVersions[p.ProtocolVersion] {
			version = p.ProtocolVersion
		}
		reply.Result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "desktop-code-view", "title": "Remote development desktop code view", "version": s.version},
			"instructions":    mcpInstructions,
		}
	case "ping":
		reply.Result = map[string]any{}
	case "tools/list":
		reply.Result = map[string]any{"tools": []any{map[string]any{
			"name":        toolName,
			"title":       "Code view link",
			"description": toolDescription,
			"inputSchema": toolSchema,
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
		}}}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			reply.Error = &rpcError{-32602, "invalid params"}
			break
		}
		if p.Name != toolName {
			reply.Error = &rpcError{-32602, "unknown tool: " + p.Name}
			break
		}
		reply.Result = s.call(p.Arguments)
	default:
		reply.Error = &rpcError{-32601, "method not found: " + m.Method}
	}
	return reply
}

func toolText(text string, isErr bool) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "isError": isErr}
}

// call runs code_view_link. Failures are tool results the agent reads, not protocol errors.
func (s *mcpServer) call(raw json.RawMessage) map[string]any {
	var a struct {
		Root string          `json:"root"`
		File string          `json:"file"`
		Line json.RawMessage `json:"line"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return toolText("code_view_link: arguments must be {root, file?, line?}", true)
		}
	}
	line, err := parseLine(a.Line)
	if err != nil {
		return toolText("code_view_link: "+err.Error(), true)
	}
	t, err := s.svc.resolveLink(a.Root, a.File, line, s.cwd, s.session)
	if err != nil {
		return toolText("code_view_link: "+err.Error(), true)
	}
	return toolText(viewURL(s.public, t.root.ID, t.rel, t.line), false)
}

// parseLine accepts a line as a JSON number or a numeric string; absent or null is none.
func parseLine(raw json.RawMessage) (int, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, nil
	}
	if unq, err := strconv.Unquote(s); err == nil {
		s = strings.TrimSpace(unq)
		if s == "" {
			return 0, nil
		}
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || n != float64(int(n)) || n < 1 {
		return 0, errors.New("line must be a whole number, 1 or more")
	}
	return int(n), nil
}
