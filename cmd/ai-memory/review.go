package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/memorychange"
	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

// Only the HAProxy service account can connect to this listener. Never mount
// it on the agent socket or expose a generic MCP or proposal-ID approval here.
type reviews struct {
	service *service
	mu      sync.Mutex
	tickets map[string]ticket
}
type ticket struct {
	digest  [32]byte
	expires time.Time
}

func (h *reviews) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	fail := func(code int, msg string) { platform.WriteJSON(w, code, object{"error": msg}) }
	if r.Method != "POST" || (r.URL.Path != "/memory-review/prepare" && r.URL.Path != "/memory-review/confirm") || r.URL.RawQuery != "" {
		fail(404, "unknown review request")
		return
	}
	if platform.CheckOrigin(r) != nil || r.Header.Get("Origin") != "https://"+r.Host || r.Header.Get("Sec-Fetch-Site") != "same-origin" {
		fail(403, "use the signed-in desktop to review this change")
		return
	}
	var req struct {
		Edit    memorychange.Edit `json:"edit"`
		Ticket  string            `json:"ticket"`
		Confirm bool              `json:"confirm"`
	}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMessage))
	dec.DisallowUnknownFields()
	if ct != "application/json" || dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		fail(400, "expected one knowledge edit")
		return
	}
	e := req.Edit
	s := h.service
	s.mu.RLock()
	old, ready := s.docs[e.Path], s.revision != ""
	s.mu.RUnlock()
	if !ready {
		fail(503, "memory not ready")
		return
	}
	p := proposal{document: document{e.Path, e.Text}, Base: e.Base}
	if e.Action == "remove" {
		p.Action = e.Action
	}
	if !knowledgePath(e.Path) || p.validate() != nil {
		fail(400, "invalid knowledge document or scope")
		return
	}
	if err := e.Validate(old, pointID(old)); err != nil {
		fail(409, err.Error()+". Refresh and review again.")
		return
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		fail(400, "invalid edit")
		return
	}
	digest := sha256.Sum256(data)
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for key, t := range h.tickets {
		if !now.Before(t.expires) {
			delete(h.tickets, key)
		}
	}
	if r.URL.Path == "/memory-review/prepare" {
		if req.Confirm || req.Ticket != "" {
			fail(400, "review the edit first")
			return
		}
		if len(h.tickets) >= 128 {
			fail(429, "too many open reviews")
			return
		}
		if h.tickets == nil {
			h.tickets = make(map[string]ticket)
		}
		key := rand.Text()
		h.tickets[key] = ticket{digest, now.Add(10 * time.Minute)}
		platform.WriteJSON(w, 200, object{"ticket": key, "previous": old})
		return
	}
	t, ok := h.tickets[req.Ticket]
	delete(h.tickets, req.Ticket)
	if !req.Confirm || !ok || t.digest != digest {
		fail(409, "review expired or changed, review the diff again")
		return
	}
	// Use the same content-addressed proposal and conflict checks as host review.
	id := pointID(string(data))
	pending := "state/pending/" + id + ".json"
	if _, err = propose(arguments{Path: e.Path, Text: e.Text, Base: e.Base, Action: p.Action}); err == nil {
		var actual []byte
		actual, err = os.ReadFile(pending)
		if err == nil && sha256.Sum256(actual) != digest {
			fail(409, "pending proposal changed")
			return
		}
		if err == nil {
			err = os.Rename(pending, "state/approved/"+id+".json")
		}
	}
	if err != nil {
		fail(503, "could not queue the reviewed change")
		return
	}
	platform.WriteJSON(w, 202, object{"queued": id})
}
