package codeview

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	// Tools are served beside code_view_link, such as the Published Sites tools, and
	// Instructions is added to what initialize says about the server.
	Tools        []MCPTool
	Instructions string
}

// MCPTool is a tool served beside code_view_link. Call gets the tool's arguments as sent; an
// error it returns is a tool result the agent reads, prefixed with the tool's name.
type MCPTool struct {
	Name        string
	Title       string
	Description string
	InputSchema map[string]any
	Annotations map[string]any
	Call        func(ctx context.Context, c *MCPCaller, args json.RawMessage) (string, error)
	// Timeout bounds one call; 0 is mcpCallTimeout. A tool that copies files, such as
	// file_request_download, needs longer.
	Timeout time.Duration
}

// mcpCallTimeout bounds one call of a tool other than code_view_link.
const mcpCallTimeout = 45 * time.Second

// MCPCaller is the agent a tool call comes from, as this server knows it: the AoE session it
// works for (found from the environment aoe gave it, see callerSession, and checked against
// aoe's records on every call), its working directory, and the site's address.
type MCPCaller struct{ s *mcpServer }

// Session returns the caller's AoE session, which must be in aoe's records and not archived.
// An agent cannot name another session: it is never taken from the tool's arguments.
func (c *MCPCaller) Session() (Session, error) {
	sess, err := c.s.liveSession()
	if err != nil {
		return Session{}, err
	}
	return sessionOf(sess), nil
}

// Checkout resolves root (absolute, or relative to the agent's working directory) to the
// checkout of the caller's session it is in (see sessionCheckout).
func (c *MCPCaller) Checkout(sess Session, root string) (Checkout, error) {
	s, ok := c.s.svc.aoe.find(sess.ID)
	if !ok || s.ID != c.s.session {
		return Checkout{}, errors.New("the AoE session is no longer in aoe's records")
	}
	return c.s.svc.sessionCheckout(s, root, c.s.cwd)
}

// FileCheckout resolves dir as Checkout does, for the file transfer tools. A session launched
// in the home directory has no checkout of its own there (the home directory is never a
// root), so for it a project directory under the home directory is accepted as well, when it
// is allowed as a root (not the home directory itself, configuration and credential
// directories, desktop-server's state or Git's own data): the Git working tree holding it, or
// the directory itself without Git.
func (c *MCPCaller) FileCheckout(sess Session, dir string) (Checkout, error) {
	co, err := c.Checkout(sess, dir)
	if err == nil {
		return co, nil
	}
	s, ok := c.s.svc.aoe.find(sess.ID)
	if !ok || s.ID != c.s.session || s.Archived {
		return Checkout{}, err
	}
	home := c.s.svc.pol.home
	launch, lerr := canonical(s.Path, "")
	if home == "" || lerr != nil || launch != home {
		return Checkout{}, err
	}
	d, derr := canonical(strings.TrimSpace(dir), c.s.cwd)
	if derr != nil || d == home || !within(d, home) || hasGitElement(d) {
		return Checkout{}, err
	}
	if fi, serr := os.Stat(d); serr != nil || !fi.IsDir() {
		return Checkout{}, err
	}
	top := d
	if g, isGit := c.s.svc.checkoutOf(d); isGit {
		top = g.top
	}
	if c.s.svc.pol.allow(d) != nil || c.s.svc.pol.allow(top) != nil || !within(top, home) {
		return Checkout{}, err
	}
	out, found := c.s.svc.describe(top)
	if !found {
		return Checkout{}, err
	}
	return out, nil
}

// Cwd is the agent's working directory, which relative paths are relative to.
func (c *MCPCaller) Cwd() string { return c.s.cwd }

// PublicURL is the site's address links start with, e.g. https://remotedev.ws.
func (c *MCPCaller) PublicURL() string { return c.s.public }

func (s *mcpServer) liveSession() (aoeSession, error) {
	if s.session == "" {
		return aoeSession{}, errors.New("this agent is not running in an AoE session (no AOE_INSTANCE_ID or AOE_ARTIFACT_DIR " +
			"in its environment or its parents'), so nothing can be done for a session")
	}
	sess, ok := s.svc.aoe.find(s.session)
	if !ok {
		return aoeSession{}, fmt.Errorf("AoE session %s is not in aoe's records (removed or trashed)", s.session)
	}
	if sess.Archived {
		return aoeSession{}, fmt.Errorf("AoE session %q is archived; unarchive it first", sess.Title)
	}
	return sess, nil
}

// mcpVersions are the MCP protocol versions this server speaks; the tools part is the same in all.
var mcpVersions = map[string]bool{"2024-11-05": true, "2025-03-26": true, "2025-06-18": true, "2025-11-25": true}

const mcpLatest = "2025-06-18"

const toolName = "code_view_link"

var toolDescription = "Get a link to read code in the remote development desktop's code view: a complete https URL " +
	"for a worktree or project directory, optionally at a file and line. The view is read-only and shows the files as " +
	"they are on disk now, uncommitted and new files included. Each worktree has its own stable link; a directory " +
	"inside a worktree resolves to the worktree. Set root to the working tree you mean: for a linked Git worktree, the " +
	"worktree's own directory (what `git rev-parse --show-toplevel` prints inside it). " +
	"In AoE's structured view, the desktop's File Workspaces menu finds the Git worktrees of this session's repository " +
	"that your tool calls read, edit or run in by itself; you do not need to call this to list them. A checkout it " +
	"cannot see that way, such as a clone of another repository or any checkout of a terminal session, is listed with " +
	"this session once you link it. " +
	"Use it when the user asks for a link to code, or when a link helps your report, and post the URL it returns. " +
	"Calling again for the same checkout returns the same link."

// mcpInstructions is what initialize tells the agent about the server as a whole.
var mcpInstructions = "This server links code on this machine to the remote development desktop's code view. " +
	"Use " + toolName + " to give the user a link to code (a worktree, a file, a line) and post the link it returns. " +
	"In AoE's structured view the desktop lists the Git worktrees of this session's repository that your tool calls " +
	"work in without your help; link a checkout yourself only when it is outside them, such as a clone of another " +
	"repository, or in a terminal session when you begin work in a checkout other than the launch directory. For a linked Git " +
	"worktree, set root to the worktree's own directory (what `git rev-parse --show-toplevel` prints inside it). " +
	"Do not search for checkouts to link."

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
	ctx          context.Context
	svc          *service
	public       string
	session      string
	cwd          string
	version      string
	tools        []MCPTool
	instructions string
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
	seen := map[string]bool{toolName: true}
	for _, t := range opt.Tools {
		if t.Name == "" || seen[t.Name] || t.Call == nil {
			return fmt.Errorf("MCP tool %q is unnamed, a duplicate or has no call", t.Name)
		}
		seen[t.Name] = true
	}
	instructions := mcpInstructions
	if opt.Instructions != "" {
		instructions += " " + opt.Instructions
	}
	s := &mcpServer{
		ctx:          ctx,
		svc:          newService(opt.Home, opt.AOEConfig, opt.StateDir, opt.Now),
		public:       public,
		session:      opt.Session,
		cwd:          opt.Cwd,
		version:      opt.Version,
		tools:        opt.Tools,
		instructions: instructions,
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
			"instructions":    s.instructions,
		}
	case "ping":
		reply.Result = map[string]any{}
	case "tools/list":
		tools := []any{map[string]any{
			"name":        toolName,
			"title":       "Code view link",
			"description": toolDescription,
			"inputSchema": toolSchema,
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
		}}
		for _, t := range s.tools {
			entry := map[string]any{"name": t.Name, "title": t.Title, "description": t.Description, "inputSchema": t.InputSchema}
			if t.Annotations != nil {
				entry["annotations"] = t.Annotations
			}
			tools = append(tools, entry)
		}
		reply.Result = map[string]any{"tools": tools}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			reply.Error = &rpcError{-32602, "invalid params"}
			break
		}
		if p.Name == toolName {
			reply.Result = s.call(p.Arguments)
			break
		}
		if t := s.tool(p.Name); t != nil {
			reply.Result = s.callTool(t, p.Arguments)
			break
		}
		reply.Error = &rpcError{-32602, "unknown tool: " + p.Name}
	default:
		reply.Error = &rpcError{-32601, "method not found: " + m.Method}
	}
	return reply
}

func toolText(text string, isErr bool) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "isError": isErr}
}

func (s *mcpServer) tool(name string) *MCPTool {
	for i := range s.tools {
		if s.tools[i].Name == name {
			return &s.tools[i]
		}
	}
	return nil
}

// callTool runs one of the extra tools, bounded in time. Failures are tool results too.
func (s *mcpServer) callTool(t *MCPTool, args json.RawMessage) map[string]any {
	base := s.ctx
	if base == nil {
		base = context.Background()
	}
	timeout := mcpCallTimeout
	if t.Timeout > 0 {
		timeout = t.Timeout
	}
	ctx, cancel := context.WithTimeout(base, timeout)
	defer cancel()
	text, err := t.Call(ctx, &MCPCaller{s: s}, args)
	if err != nil {
		return toolText(t.Name+": "+err.Error(), true)
	}
	return toolText(text, false)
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
