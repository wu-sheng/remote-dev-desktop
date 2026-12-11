package usage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// kiroSource reads Kiro CLI sessions (~/.kiro/sessions/cli/*.json). Kiro rewrites the
// whole file as a session goes on, so a changed file is read again in full. Each user
// turn records its model, tokens and the credits it was metered.
type kiroSource struct {
	dir   string
	files map[string]*kiroFile
}

type kiroFile struct {
	size    int64
	modTime time.Time
	b       buckets
	last    time.Time
	recent  []recentEvent
}

type kiroSession struct {
	SessionID    string `json:"session_id"`
	CWD          string `json:"cwd"`
	SessionState struct {
		ConversationMetadata struct {
			Turns []struct {
				EndTimestamp time.Time `json:"end_timestamp"`
				Model        string    `json:"model"`
				Input        int64     `json:"input_token_count"`
				Output       int64     `json:"output_token_count"`
				CacheRead    int64     `json:"cache_read_input_token_count"`
				CacheWrite   int64     `json:"cache_write_input_token_count"`
				Requests     int64     `json:"total_request_count"`
				Metering     []struct {
					Value float64 `json:"value"`
					Unit  string  `json:"unit"`
				} `json:"metering_usage"`
			} `json:"user_turn_metadatas"`
		} `json:"conversation_metadata"`
	} `json:"session_state"`
}

func newKiroSource(dir string) *kiroSource {
	return &kiroSource{dir: dir, files: map[string]*kiroFile{}}
}

func (s *kiroSource) scan(now time.Time) {
	present := map[string]bool{}
	paths, _ := filepath.Glob(filepath.Join(s.dir, "sessions", "cli", "*.json"))
	for _, path := range paths {
		st, err := os.Stat(path)
		if err != nil || tooOld(st.ModTime(), now) {
			continue
		}
		present[path] = true
		f := s.files[path]
		if f != nil && f.size == st.Size() && f.modTime.Equal(st.ModTime()) {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var sess kiroSession
		if json.Unmarshal(b, &sess) != nil {
			continue // mid-write; try again on the next scan
		}
		f = &kiroFile{size: st.Size(), modTime: st.ModTime(), b: buckets{}}
		for _, t := range sess.SessionState.ConversationMetadata.Turns {
			if t.EndTimestamp.IsZero() {
				continue
			}
			tot := Totals{Input: t.Input, Output: t.Output, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite, Requests: max(1, t.Requests)}
			for _, m := range t.Metering {
				if strings.HasPrefix(m.Unit, "credit") {
					tot.Credits += m.Value
				}
			}
			f.b.add(t.EndTimestamp, t.Model, tot)
			if t.EndTimestamp.After(f.last) {
				f.last = t.EndTimestamp
			}
			if !expired(t.EndTimestamp, now) {
				session := sess.SessionID
				if session == "" {
					session = strings.TrimSuffix(filepath.Base(path), ".json")
				}
				f.recent = append(f.recent, recentEvent{at: t.EndTimestamp, session: session, cwd: sess.CWD, via: "kiro-cli", model: t.Model, t: tot})
			}
		}
		s.files[path] = f
	}
	for path := range s.files {
		if !present[path] {
			delete(s.files, path)
		}
	}
	for _, f := range s.files {
		f.b.prune(now)
		f.recent = pruneRecent(f.recent, now)
	}
}

func (s *kiroSource) recent(now time.Time) []recentEvent {
	var evs []recentEvent
	for _, f := range s.files {
		evs = append(evs, f.recent...)
	}
	return evs
}

func (s *kiroSource) usage(now time.Time) *Usage {
	var srcs []buckets
	var last time.Time
	for _, f := range s.files {
		srcs = append(srcs, f.b)
		if f.last.After(last) {
			last = f.last
		}
	}
	u := summarize(now, "credits", srcs, last)
	u.Files = len(s.files)
	return u
}
