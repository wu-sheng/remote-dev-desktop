package memory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
	"github.com/wu-sheng/remote-dev-desktop/internal/usage"
)

const (
	prefix     = platform.Prefix + "memory"
	maxBody    = 128 << 10
	maxAsks    = 3 // agent runs at a time, for every tab together
	maxPathLen = 300
)

// keepalive is how often a waiting answer sends a byte: HAProxy ends a response that is silent
// for two minutes. A variable for the tests.
var keepalive = 15 * time.Second

// Options configures the memory module.
type Options struct {
	Client *Client
	// Agents lists the agents aoe names on this machine.
	Agents func() ([]usage.Agent, error)
	Logger *slog.Logger
}

// Module serves the Memory view's calls. Every one only reads.
type Module struct {
	client *Client
	agents func() ([]usage.Agent, error)
	log    *slog.Logger
	slots  chan struct{}
}

// New returns the memory module.
func New(o Options) *Module {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Module{client: o.Client, agents: o.Agents, log: o.Logger, slots: make(chan struct{}, maxAsks)}
}

// Name is the module name on the platform.
func (*Module) Name() string { return "memory" }

// Run has no background work.
func (*Module) Run(ctx context.Context) { <-ctx.Done() }

// Register adds the module's calls. Questions and searches are POSTs to keep their text out of
// request logs; they change nothing.
func (m *Module) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+prefix, m.guard(m.catalog))
	mux.HandleFunc("GET "+prefix+"/history", m.guard(m.history))
	mux.HandleFunc("GET "+prefix+"/record", m.guard(m.record))
	mux.HandleFunc("GET "+prefix+"/agents", m.guard(m.listAgents))
	mux.HandleFunc("POST "+prefix+"/search", m.guard(m.search))
	mux.HandleFunc("POST "+prefix+"/ask", m.guard(m.serveAsk))
}

func (m *Module) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Referrer-Policy", "no-referrer")
		if err := platform.CheckOrigin(r); err != nil {
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		next(w, r)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	platform.WriteJSON(w, status, map[string]string{"error": msg})
}

func (m *Module) catalog(w http.ResponseWriter, r *http.Request) {
	s := Scope{Repo: r.URL.Query().Get("repo"), Task: r.URL.Query().Get("task")}
	if err := s.check(); err != nil {
		m.fail(w, err)
		return
	}
	cat, err := m.client.Catalog(r.Context(), s)
	if err != nil {
		m.fail(w, err)
		return
	}
	type entry struct {
		Path    string `json:"path"`
		Version string `json:"version"`
	}
	list := make([]entry, 0, len(cat.Documents))
	for _, p := range cat.Documents {
		list = append(list, entry{p, cat.Versions[p]})
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"records": list, "revision": cat.Revision, "last_sync": cat.LastSync})
}

// history exposes approved paths and commit IDs only. Query text, user
// activity, pending proposals and live session data never enter this feed.
func (m *Module) history(w http.ResponseWriter, r *http.Request) {
	text, err := m.client.call(r.Context(), toolHistory, nil)
	if err != nil {
		m.fail(w, err)
		return
	}
	var history struct {
		Repository string `json:"repository"`
		Events     []struct {
			Commit  string     `json:"commit"`
			Created time.Time  `json:"created"`
			Synced  *time.Time `json:"synced,omitempty"`
			Changes []struct {
				Path   string `json:"path"`
				Action string `json:"action"`
			} `json:"changes"`
		} `json:"events"`
	}
	if json.Unmarshal([]byte(text), &history) != nil || history.Events == nil {
		m.fail(w, errReply)
		return
	}
	platform.WriteJSON(w, http.StatusOK, history)
}

func (m *Module) record(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" || len(path) > maxPathLen {
		m.fail(w, &inputError{"which record?"})
		return
	}
	rec, err := m.client.Read(r.Context(), path)
	if err != nil {
		m.fail(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, rec)
}

// listAgents says which of aoe's agents can answer a read-only question here. The page takes the
// list of agents itself from aoe.
func (m *Module) listAgents(w http.ResponseWriter, _ *http.Request) {
	list, err := m.agents()
	if err != nil {
		m.log.Warn("memory: agents", "error", err)
		writeError(w, http.StatusInternalServerError, "aoe's agents cannot be read")
		return
	}
	type entry struct {
		Name       string `json:"name"`
		Base       string `json:"base,omitempty"`
		Search     bool   `json:"search"`
		Reason     string `json:"reason,omitempty"`
		Unattended bool   `json:"unattended,omitempty"`
	}
	out := make([]entry, 0, len(list))
	for _, a := range list {
		ok, why := searchable(a)
		out = append(out, entry{a.Tool, a.Base, ok, why, a.Unattended})
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"agents": out})
}

func (m *Module) search(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Query string `json:"query"`
		Scope
	}
	if !m.body(w, r, &q) {
		return
	}
	if err := (Question{Question: q.Query, Scope: q.Scope}).check(); err != nil {
		m.fail(w, err)
		return
	}
	found, err := m.client.Search(r.Context(), clipBytes(q.Query, maxQuery), q.Scope)
	if err != nil {
		m.fail(w, err)
		return
	}
	if found == nil {
		found = []Passage{}
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"passages": found})
}

// serveAsk answers a question with the one agent it names, never another. The answer can take
// minutes, so once the question is accepted the response starts with status 200 and sends
// blank lines until its JSON object: the answer, or {"error": …}. Leaving the page ends the run.
func (m *Module) serveAsk(w http.ResponseWriter, r *http.Request) {
	var q Question
	if !m.body(w, r, &q) {
		return
	}
	if err := q.check(); err != nil {
		m.fail(w, err)
		return
	}
	list, err := m.agents()
	if err != nil {
		m.log.Warn("memory: agents", "error", err)
		writeError(w, http.StatusInternalServerError, "aoe's agents cannot be read, so no agent was asked")
		return
	}
	var agent *usage.Agent
	for i := range list {
		if list[i].Tool == q.Agent {
			agent = &list[i]
		}
	}
	if agent == nil {
		m.fail(w, &inputError{"aoe has no agent of this name here, so no agent was asked"})
		return
	}
	if ok, why := searchable(*agent); !ok {
		writeError(w, http.StatusConflict, "No agent was asked: "+why+".")
		return
	}
	select {
	case m.slots <- struct{}{}:
		defer func() { <-m.slots }()
	default:
		writeError(w, http.StatusTooManyRequests, "Other questions are still being answered. Try again shortly.")
		return
	}

	type outcome struct {
		answer Answer
		err    error
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	done := make(chan outcome, 1)
	go func() {
		a, err := m.ask(ctx, q, *agent)
		done <- outcome{a, err}
	}()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	flush := http.NewResponseController(w)
	_ = flush.Flush()
	tick := time.NewTicker(keepalive)
	defer tick.Stop()
	for {
		select {
		case o := <-done:
			if o.err != nil {
				_, msg := m.explain(o.err)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
				return
			}
			_ = json.NewEncoder(w).Encode(o.answer)
			return
		case <-tick.C:
			if _, err := io.WriteString(w, "\n"); err != nil {
				cancel()
			}
			_ = flush.Flush()
		}
	}
}

func (m *Module) body(w http.ResponseWriter, r *http.Request, v any) bool {
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "the request must be JSON")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			writeError(w, http.StatusRequestEntityTooLarge, "the request is too large")
		} else {
			writeError(w, http.StatusBadRequest, "the request cannot be read")
		}
		return false
	}
	return true
}

func (m *Module) fail(w http.ResponseWriter, err error) {
	status, msg := m.explain(err)
	writeError(w, status, msg)
}

// explain turns an error into a status and words for the page. Only errors made for the user are
// shown; others are logged, never with a question's text.
func (m *Module) explain(err error) (int, string) {
	var in *inputError
	var tool *ToolError
	var agent *agentError
	switch {
	case errors.As(err, &in):
		return http.StatusBadRequest, in.msg
	case errors.Is(err, ErrOffline):
		return http.StatusServiceUnavailable, "The shared memory service is not running."
	case errors.As(err, &tool):
		return http.StatusBadGateway, "The shared memory service answered: " + clip(tool.Message, 300)
	case errors.Is(err, errReply):
		m.log.Warn("memory: the service's answer could not be read")
		return http.StatusBadGateway, "The shared memory service sent an answer the desktop cannot read."
	case errors.Is(err, errNotReadOnly):
		m.log.Warn("memory: unexpected agent tool activity or startup configuration")
		return http.StatusBadGateway, "The agent failed its read-only check. The desktop stopped it and discarded the answer."
	case errors.As(err, &agent):
		return http.StatusBadGateway, "The agent failed: " + agent.msg
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "The answer took too long, so the run was stopped."
	case errors.Is(err, context.Canceled):
		return http.StatusRequestTimeout, "The question was cancelled."
	}
	m.log.Warn("memory: call failed", "error", err)
	return http.StatusBadGateway, "The shared memory service cannot be reached."
}
