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

// inWindow tells whether an event at `at` still belongs in the active window.
func inWindow(at, now time.Time) bool { return at.After(now.Add(-activeWindow)) }

// pruneRecent drops events that have left the active window.
func pruneRecent(evs []recentEvent, now time.Time) []recentEvent {
	out := evs[:0]
	for _, e := range evs {
		if inWindow(e.at, now) {
			out = append(out, e)
		}
	}
	return out
}

// aoeSession is what the desktop shows of an aoe session.
type aoeSession struct{ id, title, group string }

// readAOESessions maps the agents' own session ids to aoe sessions, from every aoe profile's
// sessions.json next to aoe's config. aoe records the id it observed from the agent (Claude
// Code's session id, Codex's thread id, Kiro's session id).
func readAOESessions(aoeConfig string) map[string]aoeSession {
	idx := map[string]aoeSession{}
	paths, _ := filepath.Glob(filepath.Join(filepath.Dir(aoeConfig), "profiles", "*", "sessions.json"))
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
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
		if json.Unmarshal(b, &sessions) != nil {
			continue
		}
		for _, s := range sessions {
			a := aoeSession{id: s.ID, title: s.Title, group: s.Group}
			if s.ACPSessionID != "" {
				idx[s.ACPSessionID] = a
			}
			if s.Binding != nil && s.Binding.SessionID != "" {
				idx[s.Binding.SessionID] = a
			}
		}
	}
	return idx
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
