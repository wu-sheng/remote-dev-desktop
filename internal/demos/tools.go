package demos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"

	"github.com/wu-sheng/remote-dev-desktop/internal/codeview"
)

// The Published Sites MCP tools, served by `desktop-server mcp` beside code_view_link:
// demo_publish, demo_list and demo_unpublish. Each call is made for the agent's own AoE
// session, found from the environment aoe gave it and checked against aoe's records (live and
// not archived); no tool takes a session as an argument.

// Instructions is what initialize adds about the demo tools.
const Instructions = "The demo tools share a web app running on this machine: demo_publish gives an app serving " +
	"HTTP on 127.0.0.1:<port> an https link of its own, demo_list shows this session's demos and demo_unpublish ends " +
	"one's public access. Publish only when the user asks to share or demo a running app. Visitors sign in to the " +
	"desktop first, then to the app, which keeps its own login."

// PlatformPorts are the loopback ports of the desktop itself, which are never published: the
// AoE dashboard, the demo gateway, desktop-server (listen is its --listen address) and
// HAProxy's test instance. The gateway refuses them as well.
func PlatformPorts(listen string) map[int]string {
	ports := map[int]string{8080: "the AoE dashboard", 8091: "the demo gateway", 18443: "the HAProxy test instance"}
	if _, p, err := net.SplitHostPort(listen); err == nil {
		if n, err := strconv.Atoi(p); err == nil {
			ports[n] = "desktop-server"
		}
	}
	return ports
}

// ToolOptions configures the demo tools.
type ToolOptions struct {
	Client   *Client
	Reserved map[int]string // ports never published, and what uses them
}

// caller is what a tool needs of the agent calling it (codeview.MCPCaller).
type caller interface {
	Session() (codeview.Session, error)
	Checkout(codeview.Session, string) (codeview.Checkout, error)
	PublicURL() string
}

type tools struct {
	client   *Client
	reserved map[int]string
}

// Tools returns the demo tools. They never connect to the app themselves: the gateway checks
// the port's listener when it publishes, and reports whether the app still listens.
func Tools(o ToolOptions) []codeview.MCPTool {
	t := &tools{client: o.Client, reserved: o.Reserved}
	return []codeview.MCPTool{
		{
			Name:  "demo_publish",
			Title: "Publish a demo",
			Description: "Publish a web app that runs on this machine as a demo: an https link of its own that the user " +
				"can open and share with whoever may sign in to the remote development desktop. Start the app first, " +
				"listening on 127.0.0.1:<port> (IPv4 loopback, under this user); the demo gateway checks that listener " +
				"and refuses anything else. Opening the link asks for the desktop sign-in, then " +
				"shows the app in its own origin with its own login, which publishing leaves as it is: an app without " +
				"a login of its own is open to everyone who can sign in to the desktop. name is the demo's slug " +
				"(lowercase letters, digits and hyphens, at most 63, e.g. ai-agent-monitoring); root is the worktree " +
				"or project directory the app is served from (absolute, or relative to the current directory), for the " +
				"desktop's Published Sites menu. Publish only when the user asks to share or demo a running app, and post " +
				"the link it returns. Publishing the same name, port, root and environment again returns the same demo. " +
				"Sites stay listed until explicitly unpublished, even if the app stops. Run the app as a persistent " +
				"user service independent of the agent session. After an app restart, publish again with the same " +
				"name, root, port and environment in the same session to reconnect its link. Publishing does not start or stop the app. " +
				"environment is optional: only when the app needs a fixed address, such as for an SSO callback URL, give " +
				"one lowercase DNS label (e.g. observability-local) and the demo is served at " +
				"https://<environment>.demo.<site>/ instead of a random host. The first publication reserves the " +
				"environment for this project (the repository, shared by its worktrees, or the directory without Git) on " +
				"this machine for good; another project can never have it. Leave it out for an ordinary demo.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{"type": "string", "pattern": namePattern.String(), "maxLength": 63,
						"description": "The demo's slug, its name in Published Sites: lowercase letters, digits and hyphens, at most 63."},
					"port": map[string]any{"type": "integer", "minimum": 1024, "maximum": 65535,
						"description": "The port the app listens on, on 127.0.0.1."},
					"root": map[string]any{"type": "string", "description": "The worktree or project directory the app " +
						"is served from: absolute, or relative to the current directory."},
					"environment": map[string]any{"type": "string", "pattern": labelPattern.String(), "maxLength": 63,
						"description": "Optional: a static environment, one lowercase DNS label, served at " +
							"https://<environment>.demo.<site>/ and reserved for this project. Only for an app that needs a fixed address."},
				},
				"required":             []string{"name", "port", "root"},
				"additionalProperties": false,
			},
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": true},
			Call: func(ctx context.Context, c *codeview.MCPCaller, raw json.RawMessage) (string, error) {
				return t.publish(ctx, c, raw)
			},
		},
		{
			Name:  "demo_list",
			Title: "List published demos",
			Description: "List the demos this AoE session published, with each one's id, link, port, root, branch, " +
				"static environment if any, and whether its app is running. Demos of other sessions are counted, not listed.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
			Annotations: map[string]any{"readOnlyHint": true, "openWorldHint": false},
			Call: func(ctx context.Context, c *codeview.MCPCaller, raw json.RawMessage) (string, error) {
				return t.list(ctx, c, raw)
			},
		},
		{
			Name:  "demo_unpublish",
			Title: "Unpublish a demo",
			Description: "Unpublish a demo this AoE session published, by the id demo_publish or demo_list gave. Its " +
				"link stops working at once. The app is not stopped: it keeps running on its port until you stop it. " +
				"Demos of other sessions are unpublished from the desktop's Published Sites menu.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{"type": "string", "description": "The demo's id, from demo_publish or demo_list."},
				},
				"required":             []string{"id"},
				"additionalProperties": false,
			},
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
			Call: func(ctx context.Context, c *codeview.MCPCaller, raw json.RawMessage) (string, error) {
				return t.unpublish(ctx, c, raw)
			},
		},
	}
}

// decode reads a tool's arguments strictly: an argument it does not take, such as a session,
// is an error rather than ignored.
func decode(raw json.RawMessage, v any, shape string) error {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		raw = json.RawMessage("{}")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		if strings.Contains(err.Error(), "unknown field") {
			return fmt.Errorf("arguments must be %s (%v); the AoE session is always this agent's own", shape, err)
		}
		return fmt.Errorf("arguments must be %s", shape)
	}
	return nil
}

func (t *tools) publish(ctx context.Context, c caller, raw json.RawMessage) (string, error) {
	var a struct {
		Name        string          `json:"name"`
		Port        json.RawMessage `json:"port"`
		Root        string          `json:"root"`
		Environment string          `json:"environment"`
	}
	if err := decode(raw, &a, "{name, port, root[, environment]}"); err != nil {
		return "", err
	}
	sess, err := c.Session()
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(a.Name)
	if !namePattern.MatchString(name) {
		return "", fmt.Errorf("name %q is not a slug: use lowercase letters, digits and hyphens, at most 63, "+
			"starting and ending with a letter or digit (e.g. ai-agent-monitoring)", a.Name)
	}
	env := a.Environment
	if env != "" && !validEnvironment(env) {
		return "", fmt.Errorf("environment %q is not an environment name: use one DNS label of lowercase letters, "+
			"digits and hyphens, at most 63, starting and ending with a letter or digit (e.g. observability-local), "+
			"and not 16 characters of a-z and 2-7, the shape of a random demo id; leave environment out for an "+
			"ordinary demo", clean(env))
	}
	port, err := t.port(a.Port)
	if err != nil {
		return "", err
	}
	co, err := c.Checkout(sess, a.Root)
	if err != nil {
		return "", err
	}
	req := PublishRequest{Name: name, Port: port, Session: sess.ID, SessionName: sess.Title, Root: co.Path, Branch: co.Branch}
	if env != "" {
		// The project the environment is reserved for: the repository, which every linked
		// worktree of it shares, or the directory itself without Git.
		req.Environment, req.Project = env, co.Path
		if co.Git && co.CommonDir != "" {
			req.Project = co.CommonDir
		}
	}
	// What is already published, so that a demo the gateway hands back again (it answers an
	// identical publication with the demo it has) is never taken down below.
	before, err := t.client.List(ctx)
	if err != nil {
		return "", t.gatewayFailure(err, "nothing was published")
	}
	existed := map[string]bool{}
	for _, b := range before {
		existed[b.ID] = true
	}
	d, err := t.client.Publish(ctx, req)
	if err != nil {
		return "", t.gatewayFailure(err, "nothing was published")
	}
	again := existed[d.ID]
	link, ok := demoURL(d, c.PublicURL())
	if ok && d.Environment != env {
		// Never a demo of the other kind, or of another environment, in place of the one asked for.
		ok = false
	}
	if !ok {
		if again {
			return "", fmt.Errorf("the demo gateway gave the link %q for demo %s, which was published before, not an "+
				"https link under %s/demo/ for %s; the demo was left as it was. Check the gateway's --site, or end it with "+
				"demo_unpublish(id %q)", clean(d.URL), d.ID, c.PublicURL(), wanted(env), d.ID)
		}
		// A new demo whose link the user could not open: take it down again.
		if uerr := t.client.Unpublish(ctx, d.ID, sess.ID); uerr != nil && !errors.Is(uerr, ErrNotFound) {
			return "", fmt.Errorf("the demo gateway gave the link %q, not an https link under %s/demo/ for %s, and "+
				"unpublishing it again failed (%v): end it with demo_unpublish(id %q)", clean(d.URL), c.PublicURL(), wanted(env), uerr, d.ID)
		}
		return "", fmt.Errorf("the demo gateway gave the link %q, not an https link under %s/demo/ for %s; it was "+
			"unpublished again and nothing stays published. Check the gateway's --site and version", clean(d.URL), c.PublicURL(), wanted(env))
	}
	where := co.Path
	if co.Branch != "" {
		if co.Detached {
			where += " (detached at " + co.Branch + ")"
		} else {
			where += " (branch " + co.Branch + ")"
		}
	}
	verb := "Published"
	if again {
		verb = "Already published"
	}
	lines := []string{
		fmt.Sprintf("%s %s: %s", verb, d.Name, link),
		fmt.Sprintf("id %s · app 127.0.0.1:%d · root %s · AoE session %q", d.ID, d.Port, where, sess.Title),
	}
	if env != "" {
		lines = append(lines, fmt.Sprintf("Static environment %s, reserved for this project on this machine: the link stays "+
			"the same when the project publishes it again, from any of its worktrees or sessions.", env))
	}
	if d.Status != "running" {
		return "", fmt.Errorf("%s\nThe demo gateway reports the app %s: its link does not work yet. Check that the app "+
			"still listens on 127.0.0.1:%d and see demo_list, or end it with demo_unpublish(id %q)",
			strings.Join(lines, "\n"), orUnknown(d.Status), d.Port, d.ID)
	}
	lines = append(lines,
		"Opening the link asks for the desktop sign-in first; the app then shows in its own origin with its own login, as before.",
		"Post the link for the user. demo_unpublish with this id ends its public access; the app keeps running.")
	return strings.Join(lines, "\n"), nil
}

func orUnknown(s string) string {
	if s == "" {
		return "in an unknown state"
	}
	return clean(s)
}

// wanted names the host a publication asked for, for errors.
func wanted(env string) string {
	if env == "" {
		return "a demo of its own (no environment)"
	}
	return "environment " + env
}

// port reads a port given as a JSON number or a numeric string and checks it may be published.
func (t *tools) port(raw json.RawMessage) (int, error) {
	s := strings.TrimSpace(string(raw))
	if unq, err := strconv.Unquote(s); err == nil {
		s = strings.TrimSpace(unq)
	}
	if s == "" || s == "null" {
		return 0, errors.New("port is required: the port the app listens on, on 127.0.0.1")
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || n != float64(int(n)) {
		return 0, fmt.Errorf("port %s is not a port number", s)
	}
	port := int(n)
	if port < 1024 || port > 65535 {
		return 0, fmt.Errorf("port %d cannot be published: use the app's own port, 1024 to 65535", port)
	}
	if what, ok := t.reserved[port]; ok {
		return 0, fmt.Errorf("port %d is %s, part of the desktop itself, and is never published", port, what)
	}
	return port, nil
}

func (t *tools) gatewayFailure(err error, after string) error {
	var ge *GatewayError
	switch {
	case errors.Is(err, ErrOffline):
		return fmt.Errorf("the demo gateway is not running (no answer on %s); %s. Ask the user to start it", t.client.Socket(), after)
	case errors.As(err, &ge):
		return fmt.Errorf("%v; %s", ge, after)
	}
	return fmt.Errorf("%v; %s", err, after)
}

type listed struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"` // the demo's own origin (demoURL), "" when the gateway's link is not usable
	Status      string `json:"status"`
	Port        int    `json:"port"`
	Root        string `json:"root"`
	Branch      string `json:"branch,omitempty"`
	Environment string `json:"environment,omitempty"`
}

func (t *tools) list(ctx context.Context, c caller, raw json.RawMessage) (string, error) {
	var a struct{}
	if err := decode(raw, &a, "{} (no arguments)"); err != nil {
		return "", err
	}
	sess, err := c.Session()
	if err != nil {
		return "", err
	}
	ds, err := t.client.List(ctx)
	if err != nil {
		return "", t.gatewayFailure(err, "the demos cannot be listed")
	}
	mine, others := []listed{}, 0
	for _, d := range ds {
		if d.Session != sess.ID {
			others++
			continue
		}
		link, _ := demoURL(d, c.PublicURL())
		env := ""
		if validEnvironment(d.Environment) {
			env = d.Environment
		}
		mine = append(mine, listed{ID: d.ID, Name: d.Name, URL: link, Status: d.Status, Port: d.Port, Root: d.Root, Branch: d.Branch,
			Environment: env})
	}
	sort.Slice(mine, func(i, j int) bool {
		return mine[i].Name < mine[j].Name || mine[i].Name == mine[j].Name && mine[i].ID < mine[j].ID
	})
	b, err := json.MarshalIndent(map[string]any{"session": sess.Title, "demos": mine, "other_sessions_demos": others}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (t *tools) unpublish(ctx context.Context, c caller, raw json.RawMessage) (string, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decode(raw, &a, "{id}"); err != nil {
		return "", err
	}
	sess, err := c.Session()
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(a.ID)
	if !validID(id) {
		return "", fmt.Errorf("id %q is not a demo id: use the id demo_publish or demo_list gave", a.ID)
	}
	ds, err := t.client.List(ctx)
	if err != nil {
		return "", t.gatewayFailure(err, "nothing was unpublished")
	}
	var d *Demo
	for i := range ds {
		if ds[i].ID == id {
			d = &ds[i]
		}
	}
	if d == nil {
		return "", fmt.Errorf("no published demo has id %s; demo_list shows this session's demos", id)
	}
	if d.Session != sess.ID {
		return "", fmt.Errorf("demo %s (%s) was published by another AoE session (%s); only that session, or the "+
			"desktop's Published Sites menu, can unpublish it", id, d.Name, orUnknown(d.SessionName))
	}
	if err := t.client.Unpublish(ctx, id, sess.ID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return fmt.Sprintf("Demo %s (%s) is no longer published.", id, d.Name), nil
		}
		return "", t.gatewayFailure(err, "nothing was unpublished")
	}
	return fmt.Sprintf("Unpublished %s (id %s): its link no longer opens the app. The app itself keeps running on "+
		"127.0.0.1:%d; stop it if it is no longer needed.", d.Name, id, d.Port), nil
}
