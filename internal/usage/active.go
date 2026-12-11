package usage

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// activeWindow is how far back "which sessions are using this account" looks.
const activeWindow = 15 * time.Minute

// recentEvent is one counted use of an account, kept for the active window only.
type recentEvent struct {
	at      time.Time
	session string // the agent's own session id
	cwd     string
	via     string // what started it, when known: "claude -p", "codex exec review", …
	model   string
	effort  string // reasoning effort, when the agent records it
	t       Totals
}

// clockSlack is how far ahead of the server's clock an event may be dated and still be
// reported as current; anything later waits until its time comes.
const clockSlack = time.Minute

// expired tells whether an event has left the active window (or never reached it).
func expired(at, now time.Time) bool { return !at.After(now.Add(-activeWindow)) }

// inWindow tells whether an event belongs in the active window now: not expired, and not
// dated in the future.
func inWindow(at, now time.Time) bool { return !expired(at, now) && !at.After(now.Add(clockSlack)) }

// pruneRecent drops events that have left the active window, releasing their storage.
func pruneRecent(evs []recentEvent, now time.Time) []recentEvent {
	out := evs[:0]
	for _, e := range evs {
		if !expired(e.at, now) {
			out = append(out, e)
		}
	}
	clear(evs[len(out):])
	if len(out) == 0 {
		return nil
	}
	return out
}

// aoeSession is what the desktop shows of an aoe session.
type aoeSession struct{ id, title, group string }

// aoeIndex maps the agents' own session ids to aoe sessions, from every aoe profile's
// sessions.json next to aoe's config. aoe records the id it observed from the agent (Claude
// Code's session id, Codex's thread id, Kiro's session id). A profile file that cannot be
// read or decoded right now (aoe may be rewriting it) keeps its last good contents, so its
// sessions are not mistaken for runs outside aoe.
type aoeIndex struct {
	files map[string]map[string]aoeSession
}

func (x *aoeIndex) read(aoeConfig string) map[string]aoeSession {
	if x.files == nil {
		x.files = map[string]map[string]aoeSession{}
	}
	paths, _ := filepath.Glob(filepath.Join(filepath.Dir(aoeConfig), "profiles", "*", "sessions.json"))
	present := map[string]bool{}
	for _, path := range paths {
		present[path] = true
		if m, err := readSessionsFile(path); err == nil {
			x.files[path] = m
		}
	}
	idx := map[string]aoeSession{}
	for path, m := range x.files {
		if !present[path] {
			delete(x.files, path) // the profile is gone
			continue
		}
		for k, v := range m {
			idx[k] = v
		}
	}
	return idx
}

// readAOESessions reads the index once, with no earlier contents to fall back on.
func readAOESessions(aoeConfig string) map[string]aoeSession {
	return (&aoeIndex{}).read(aoeConfig)
}

func readSessionsFile(path string) (map[string]aoeSession, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var sessions []struct {
		ID           string `json:"id"`
		Title        string `json:"title"`
		Group        string `json:"group_path"`
		ACPSessionID string `json:"acp_session_id"`
		Binding      *struct {
			SessionID string `json:"session_id"`
		} `json:"agent_session_binding"`
	}
	if err := json.Unmarshal(b, &sessions); err != nil {
		return nil, err
	}
	m := map[string]aoeSession{}
	for _, s := range sessions {
		a := aoeSession{id: s.ID, title: s.Title, group: s.Group}
		if s.ACPSessionID != "" {
			m[s.ACPSessionID] = a
		}
		if s.Binding != nil && s.Binding.SessionID != "" {
			m[s.Binding.SessionID] = a
		}
	}
	return m, nil
}

// summarizeActive groups the recent events by session: an aoe session by its aoe id, any
// other run by its own agent session id. Sessions using a watched model or effort are flagged.
func summarizeActive(now time.Time, evs []recentEvent, aoe map[string]aoeSession, watch Watch) *Active {
	act := &Active{Window: "15m", Sessions: []ActiveSession{}}
	by := map[string]int{}
	for _, e := range evs {
		if !inWindow(e.at, now) {
			continue
		}
		var key string
		var s ActiveSession
		if a, ok := aoe[e.session]; ok && e.session != "" {
			key, s = "aoe:"+a.id, ActiveSession{ID: a.id, Name: a.title, Group: a.group}
		} else {
			key = "run:" + e.session
			s = ActiveSession{Name: filepath.Base(e.cwd), Via: joinNonEmpty("outside aoe", e.via)}
			if e.cwd == "" {
				s.Name = "unknown directory"
			}
		}
		i, ok := by[key]
		if !ok {
			i = len(act.Sessions)
			by[key] = i
			act.Sessions = append(act.Sessions, s)
		}
		cur := &act.Sessions[i]
		cur.Totals.add(e.t)
		if e.at.After(cur.Last) {
			cur.Last = e.at
		}
		cur.Models, cur.Efforts = addUnique(cur.Models, e.model), addUnique(cur.Efforts, e.effort)
	}
	for i := range act.Sessions {
		s := &act.Sessions[i]
		s.Watched = watch.watched(s.Models, s.Efforts)
	}
	sort.SliceStable(act.Sessions, func(i, j int) bool { return act.Sessions[i].Last.After(act.Sessions[j].Last) })
	return act
}

// claudeVia names how a Claude Code session outside aoe was started, from the transcript's
// entrypoint ("cli" is the terminal UI, "sdk-cli" is `claude -p`).
func claudeVia(entrypoint string) string {
	switch {
	case entrypoint == "cli":
		return "claude"
	case entrypoint == "sdk-cli":
		return "claude -p"
	case strings.HasPrefix(entrypoint, "sdk"):
		return "Claude Agent SDK"
	}
	return entrypoint
}

// normModel makes "claude-fable-5.2" and "Claude-Fable-5-2" compare equal.
func normModel(s string) string { return strings.ReplaceAll(strings.ToLower(s), ".", "-") }

// watched returns the session's models and efforts that are on the watch list.
func (w Watch) watched(models, efforts []string) []string {
	var hit []string
	for _, m := range models {
		for _, p := range w.Models {
			if ok, _ := path.Match(normModel(p), normModel(m)); ok {
				hit = append(hit, m)
				break
			}
		}
	}
	for _, e := range efforts {
		for _, p := range w.Efforts {
			if strings.EqualFold(p, e) {
				hit = append(hit, e+" effort")
				break
			}
		}
	}
	return hit
}

// addUnique appends s to a sorted set of strings.
func addUnique(set []string, s string) []string {
	if s == "" {
		return set
	}
	i := sort.SearchStrings(set, s)
	if i < len(set) && set[i] == s {
		return set
	}
	return append(set[:i], append([]string{s}, set[i:]...)...)
}
