package usage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// codexSource reads Codex rollouts (<CODEX_HOME>/sessions/**/rollout-*.jsonl). Each
// token_count event carries the last call's usage and the session's running total; a
// resumed session replays old events into a new file, so an event is counted once per
// account, keyed by those totals. The newest rate_limits snapshot is the account's quota.
type codexSource struct {
	dir   string
	files map[string]*codexFile
	seen  seenSet
	now   time.Time // of the scan in progress
}

type codexFile struct {
	tail   tailFile
	b      buckets
	model  string
	effort string
	last   time.Time
	rate   *codexRate // the newest rate-limit snapshot in this file
	recent []recentEvent
	// From the session_meta header.
	session, cwd, via string
}

type codexTokens struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
	Reasoning  int64 `json:"reasoning_output_tokens"`
	Total      int64 `json:"total_tokens"`
}

type codexWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int64   `json:"window_minutes"`
	ResetsAt      int64   `json:"resets_at"`
}

type codexRate struct {
	at        time.Time
	Primary   *codexWindow `json:"primary"`
	Secondary *codexWindow `json:"secondary"`
	Credits   *struct {
		HasCredits bool   `json:"has_credits"`
		Unlimited  bool   `json:"unlimited"`
		Balance    string `json:"balance"`
	} `json:"credits"`
	PlanType string `json:"plan_type"`
}

// meaningful tells whether a snapshot says anything quota() would show: a window, a credit
// balance or a plan.
func (r *codexRate) meaningful() bool {
	return r != nil && (r.Primary != nil || r.Secondary != nil || (r.Credits != nil && r.Credits.HasCredits) || r.PlanType != "")
}

type codexLine struct {
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Payload   struct {
		Type   string `json:"type"`
		Model  string `json:"model"`
		Effort string `json:"effort"` // turn_context: the turn's reasoning effort
		Info   *struct {
			Total codexTokens `json:"total_token_usage"`
			Last  codexTokens `json:"last_token_usage"`
		} `json:"info"`
		RateLimits *codexRate `json:"rate_limits"`
		// session_meta
		ID         string          `json:"id"`
		CWD        string          `json:"cwd"`
		Originator string          `json:"originator"`
		Source     json.RawMessage `json:"source"`
	} `json:"payload"`
}

var (
	markTokenCount  = []byte(`"token_count"`)
	markTurnContext = []byte(`"turn_context"`)
	markSessionMeta = []byte(`"session_meta"`)
)

func newCodexSource(dir string) *codexSource {
	return &codexSource{dir: dir, files: map[string]*codexFile{}, seen: seenSet{}}
}

func (s *codexSource) scan(now time.Time) {
	s.now = now
	removed := map[string]bool{}
	for path, f := range s.files {
		if gone(path, f.tail.inode, now) {
			removed[path] = true
			delete(s.files, path)
		}
	}
	s.seen.forgetFiles(removed)
	s.seen.expire(now)
	_ = filepath.WalkDir(filepath.Join(s.dir, "sessions"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		if info, err := d.Info(); err != nil || tooOld(info.ModTime(), now) {
			return nil
		}
		f := s.files[path]
		if f == nil {
			f = &codexFile{tail: tailFile{path: path}, b: buckets{}}
			s.files[path] = f
		}
		reset, _ := f.tail.read(func(line []byte) { s.line(path, f, line) })
		if reset {
			s.forget(path, f)
			f.tail = tailFile{path: path}
			f.tail.read(func(line []byte) { s.line(path, f, line) })
		}
		return nil
	})
	for _, f := range s.files {
		f.b.prune(now)
		f.recent = pruneRecent(f.recent, now)
	}
}

// forget drops what a file contributed, before it is re-read.
func (s *codexSource) forget(path string, f *codexFile) {
	s.seen.forgetFiles(map[string]bool{path: true})
	*f = codexFile{tail: f.tail, b: buckets{}}
}

func (s *codexSource) line(path string, f *codexFile, line []byte) {
	isTokens := bytes.Contains(line, markTokenCount)
	if !isTokens && !bytes.Contains(line, markTurnContext) && !bytes.Contains(line, markSessionMeta) {
		return
	}
	var l codexLine
	if json.Unmarshal(line, &l) != nil {
		return
	}
	switch l.Type {
	case "session_meta":
		f.session, f.cwd, f.via = l.Payload.ID, l.Payload.CWD, codexVia(l.Payload.Originator, l.Payload.Source)
		return
	case "turn_context":
		if l.Payload.Model != "" {
			f.model = l.Payload.Model
		}
		if l.Payload.Effort != "" {
			f.effort = l.Payload.Effort
		}
		return
	}
	if l.Payload.Type != "token_count" || tooOld(l.Timestamp, s.now) {
		return
	}
	if r := l.Payload.RateLimits; r.meaningful() && (f.rate == nil || !l.Timestamp.Before(f.rate.at)) {
		r.at = l.Timestamp
		f.rate = r
	}
	info := l.Payload.Info
	if info == nil || info.Last.Total == 0 {
		return
	}
	// Every field of the running total and of the last call: a replayed event matches all of
	// them, two independent calls practically never do.
	key := fmt.Sprintf("%v/%v", info.Total, info.Last)
	if _, dup := s.seen[key]; dup {
		return
	}
	s.seen[key] = &seenEntry{file: path, at: l.Timestamp}
	last := info.Last
	// Codex includes cache writes in input_tokens. Separate them so the
	// desktop can sum the three input categories without counting them twice.
	t := Totals{
		Input: max(0, last.Input-last.Cached-last.CacheWrite), CacheRead: last.Cached, CacheWrite: last.CacheWrite,
		Output: last.Output, Reasoning: last.Reasoning, Requests: 1,
	}
	f.b.add(l.Timestamp, f.model, t)
	if l.Timestamp.After(f.last) {
		f.last = l.Timestamp
	}
	if !expired(l.Timestamp, s.now) {
		session := f.session
		if session == "" {
			session = codexThreadFromName(path)
		}
		f.recent = append(f.recent, recentEvent{at: l.Timestamp, session: session, cwd: f.cwd, via: f.via, model: f.model, effort: f.effort, t: t})
	}
}

var rolloutNameRe = regexp.MustCompile(`([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.jsonl$`)

// codexThreadFromName is the thread id in a rollout's file name (rollout-<time>-<id>.jsonl),
// for a rollout whose session_meta header could not be read.
func codexThreadFromName(path string) string {
	if m := rolloutNameRe.FindStringSubmatch(path); m != nil {
		return m[1]
	}
	return path
}

// codexVia names what started a Codex session: "codex", "codex exec", "codex exec review".
func codexVia(originator string, source json.RawMessage) string {
	via := originator
	switch originator {
	case "codex_cli_rs":
		via = "codex"
	case "codex_exec":
		via = "codex exec"
	}
	var sub struct {
		Subagent string `json:"subagent"`
	}
	if json.Unmarshal(source, &sub) == nil && sub.Subagent != "" {
		via = joinWords(via, sub.Subagent)
	}
	return via
}

func joinWords(a, b string) string {
	if a == "" {
		return b
	}
	return a + " " + b
}

func (s *codexSource) usage(now time.Time) *Usage {
	var srcs []buckets
	var last time.Time
	for _, f := range s.files {
		srcs = append(srcs, f.b)
		if f.last.After(last) {
			last = f.last
		}
	}
	u := summarize(now, "tokens", srcs, last)
	u.Files = len(s.files)
	return u
}

func (s *codexSource) recent(now time.Time) []recentEvent {
	var evs []recentEvent
	for _, f := range s.files {
		evs = append(evs, f.recent...)
	}
	return evs
}

// Read only the login mode. Neither tool names nor historical quota snapshots
// establish whether this directory is currently using an API key.
func codexAuthMode(dir string) string {
	path := filepath.Join(dir, "auth.json")
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return ""
	}
	var auth struct {
		Mode string `json:"auth_mode"`
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &auth) != nil {
		return ""
	}
	return auth.Mode
}

// quota reports the newest rate-limit snapshot in the logs still kept. Codex only records
// one when it is used, so a window that has reset since then is shown as unused.
func (s *codexSource) quota(now time.Time) *Quota {
	q := &Quota{Source: "codex session logs", FetchedAt: now}
	mode := codexAuthMode(s.dir)
	if mode == "apikey" {
		// A subscription snapshot from a previous login is unrelated to API billing.
		q.Billing = "api"
		q.Note = "Dollar balance unavailable in Codex logs. Prepaid credits have no daily reset."
		return q
	}
	var r *codexRate
	for _, f := range s.files {
		if f.rate != nil && !tooOld(f.rate.at, now) && (r == nil || f.rate.at.After(r.at)) {
			r = f.rate
		}
	}
	if r == nil {
		q.Error = "no rate-limit snapshot in the last 30 days of Codex sessions"
		return q
	}
	if mode == "chatgpt" {
		switch strings.ToLower(r.PlanType) {
		case "pro", "plus", "business", "team", "enterprise", "edu", "go":
			q.Billing = "subscription"
		}
	}
	at := r.at
	q.AsOf, q.Plan = &at, r.PlanType
	if c := r.Credits; c != nil && c.HasCredits {
		if c.Unlimited {
			q.Credits = "unlimited"
		} else {
			q.Credits = trimDecimal(c.Balance)
		}
	}
	for _, w := range []*codexWindow{r.Primary, r.Secondary} {
		if w == nil {
			continue
		}
		pct := w.UsedPercent
		win := Window{Name: windowName(w.WindowMinutes), Headline: w.WindowMinutes == 7*24*60, UsedPercent: &pct}
		if w.ResetsAt > 0 {
			t := time.Unix(w.ResetsAt, 0).UTC()
			win.ResetsAt = &t
			if t.Before(now) {
				zero := 0.0
				win.UsedPercent, win.ResetsAt = &zero, nil
				win.Detail = "reset since the last Codex use"
			}
		}
		q.Windows = append(q.Windows, win)
	}
	return q
}

func windowName(minutes int64) string {
	switch {
	case minutes == 300:
		return "5-hour"
	case minutes == 10080:
		return "week"
	case minutes > 0 && minutes%1440 == 0:
		return fmt.Sprintf("%d-day", minutes/1440)
	case minutes > 0 && minutes%60 == 0:
		return fmt.Sprintf("%d-hour", minutes/60)
	default:
		return fmt.Sprintf("%d-minute", minutes)
	}
}

// trimDecimal turns "62500.0000000000" into "62500".
func trimDecimal(s string) string {
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}
