package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// claudeSource reads Claude Code transcripts (<config dir>/projects/**/*.jsonl). Claude Code
// writes one line per content block, each repeating the message's usage, and a resumed or
// forked session copies earlier messages into a new file, so every API message is counted
// once per account by its message id, keeping the largest values seen for it.
type claudeSource struct {
	dir   string
	files map[string]*claudeFile
	seen  seenSet
	now   time.Time // of the scan in progress
}

type claudeFile struct {
	tail   tailFile
	b      buckets
	last   time.Time
	recent []recentEvent
}

func newClaudeSource(dir string) *claudeSource {
	return &claudeSource{dir: dir, files: map[string]*claudeFile{}, seen: seenSet{}}
}

type claudeLine struct {
	Type       string    `json:"type"`
	Timestamp  time.Time `json:"timestamp"`
	RequestID  string    `json:"requestId"`
	SessionID  string    `json:"sessionId"` // a subagent's lines carry its parent's
	CWD        string    `json:"cwd"`
	Entrypoint string    `json:"entrypoint"`
	Effort     string    `json:"effort"`
	Message    *struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			Input         int64 `json:"input_tokens"`
			Output        int64 `json:"output_tokens"`
			CacheCreate   int64 `json:"cache_creation_input_tokens"`
			CacheRead     int64 `json:"cache_read_input_tokens"`
			OutputDetails struct {
				Thinking int64 `json:"thinking_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	} `json:"message"`
}

var (
	markAssistant = []byte(`"assistant"`)
	markUsage     = []byte(`"usage"`)
)

func (s *claudeSource) scan(now time.Time) {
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
	_ = filepath.WalkDir(filepath.Join(s.dir, "projects"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		if info, err := d.Info(); err != nil || tooOld(info.ModTime(), now) {
			return nil // nothing in it is recent enough to report
		}
		f := s.files[path]
		if f == nil {
			f = &claudeFile{tail: tailFile{path: path}, b: buckets{}}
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
func (s *claudeSource) forget(path string, f *claudeFile) {
	s.seen.forgetFiles(map[string]bool{path: true})
	f.b, f.last, f.recent = buckets{}, time.Time{}, nil
}

func (s *claudeSource) line(path string, f *claudeFile, line []byte) {
	if !bytes.Contains(line, markAssistant) || !bytes.Contains(line, markUsage) {
		return
	}
	var l claudeLine
	if json.Unmarshal(line, &l) != nil || l.Type != "assistant" || l.Message == nil || l.Message.Usage == nil {
		return
	}
	if l.Message.Model == "" || strings.HasPrefix(l.Message.Model, "<") { // "<synthetic>" local messages
		return
	}
	if tooOld(l.Timestamp, s.now) {
		return
	}
	u := l.Message.Usage
	t := Totals{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheCreate, Reasoning: u.OutputDetails.Thinking, Requests: 1}
	key := l.Message.ID
	if key == "" {
		key = l.RequestID
	}
	owner, session := f, ""
	if key != "" {
		prev := s.seen[key]
		if prev == nil {
			s.seen[key] = &seenEntry{file: path, session: claudeSession(&l, path), at: l.Timestamp, t: t}
		} else {
			// Count only what this line adds over the copy already counted.
			d := Totals{
				Input: max(0, t.Input-prev.t.Input), Output: max(0, t.Output-prev.t.Output),
				CacheRead: max(0, t.CacheRead-prev.t.CacheRead), CacheWrite: max(0, t.CacheWrite-prev.t.CacheWrite),
				Reasoning: max(0, t.Reasoning-prev.t.Reasoning),
			}
			if d == (Totals{}) {
				return
			}
			prev.t = Totals{
				Input: max(t.Input, prev.t.Input), Output: max(t.Output, prev.t.Output),
				CacheRead: max(t.CacheRead, prev.t.CacheRead), CacheWrite: max(t.CacheWrite, prev.t.CacheWrite),
				Reasoning: max(t.Reasoning, prev.t.Reasoning), Requests: 1,
			}
			t = d
			// A copy that grows a message counted elsewhere corrects that file's tokens and
			// the session that made the request.
			if prev.file != path {
				if owner = s.files[prev.file]; owner == nil {
					owner = f
				}
				session = prev.session
			}
		}
	}
	owner.b.add(l.Timestamp, l.Message.Model, t)
	if l.Timestamp.After(f.last) {
		f.last = l.Timestamp
	}
	s.noteRecent(path, f, &l, t, session)
}

// claudeSession is the session a transcript line belongs to; a subagent's lines carry their
// parent's id.
func claudeSession(l *claudeLine, path string) string {
	if l.SessionID != "" {
		return l.SessionID
	}
	return strings.TrimSuffix(filepath.Base(path), ".jsonl")
}

// noteRecent keeps a use inside the active window, for "which sessions use this account".
func (s *claudeSource) noteRecent(path string, f *claudeFile, l *claudeLine, t Totals, session string) {
	if expired(l.Timestamp, s.now) {
		return
	}
	if session == "" {
		session = claudeSession(l, path)
	}
	f.recent = append(f.recent, recentEvent{at: l.Timestamp, session: session, cwd: l.CWD, via: claudeVia(l.Entrypoint),
		model: l.Message.Model, effort: l.Effort, t: t})
}

func (s *claudeSource) usage(now time.Time) *Usage {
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

func (s *claudeSource) recent(now time.Time) []recentEvent {
	var evs []recentEvent
	for _, f := range s.files {
		evs = append(evs, f.recent...)
	}
	return evs
}

// claudeAccountInfo is the non-secret part of a Claude Code login. The login files are read
// whole, but only these fields are decoded; tokens are never decoded, kept or sent.
type claudeAccountInfo struct {
	Plan, Tier, Org string
	Login           string // account and organization ids: tells one login from another
}

func readClaudeAccount(dir string, isDefault bool) claudeAccountInfo {
	var info claudeAccountInfo
	var creds struct {
		OAuth struct {
			SubscriptionType string `json:"subscriptionType"`
			RateLimitTier    string `json:"rateLimitTier"`
		} `json:"claudeAiOauth"`
	}
	if b, err := os.ReadFile(filepath.Join(dir, ".credentials.json")); err == nil && json.Unmarshal(b, &creds) == nil {
		info.Plan, info.Tier = creds.OAuth.SubscriptionType, creds.OAuth.RateLimitTier
	}
	cfg := claudeConfigFile(dir, isDefault)
	var acct struct {
		OAuthAccount struct {
			AccountUUID      string `json:"accountUuid"`
			OrganizationUUID string `json:"organizationUuid"`
			OrganizationName string `json:"organizationName"`
			PlanDisplayName  string `json:"planDisplayName"`
		} `json:"oauthAccount"`
	}
	if b, err := os.ReadFile(cfg); err == nil && json.Unmarshal(b, &acct) == nil {
		info.Org = acct.OAuthAccount.OrganizationName
		if acct.OAuthAccount.AccountUUID != "" {
			info.Login = acct.OAuthAccount.AccountUUID + "/" + acct.OAuthAccount.OrganizationUUID
		}
		if acct.OAuthAccount.PlanDisplayName != "" {
			info.Plan = acct.OAuthAccount.PlanDisplayName
		}
	}
	return info
}

// claudeConfigFile is where Claude Code keeps an account's settings and login details:
// ~/.claude.json for the default login, <config dir>/.claude.json for any other.
func claudeConfigFile(dir string, isDefault bool) string {
	if isDefault {
		return filepath.Join(filepath.Dir(dir), ".claude.json")
	}
	return filepath.Join(dir, ".claude.json")
}

// planLabel turns "max" + "default_claude_max_20x" into "Max 20x".
func planLabel(plan, tier string) string {
	if plan == "" {
		return ""
	}
	label := titleCase(plan)
	if m := tierMultiplierRe.FindStringSubmatch(tier); m != nil && strings.EqualFold(plan, "max") {
		label += " " + m[1]
	}
	return label
}

// fetchClaudeQuota runs Claude Code's own /usage command for one account. It loads only
// project settings, from an empty private directory, so no user or project hooks run, and
// keeps no session on disk.
func fetchClaudeQuota(ctx context.Context, bin, dir string, isDefault bool, now func() time.Time) *Quota {
	q := &Quota{Source: "claude /usage", FetchedAt: now()}
	var env []string
	if !isDefault {
		env = append(env, "CLAUDE_CONFIG_DIR="+dir)
	}
	out, err := runCLI(ctx, bin, []string{"-p", "/usage", "--output-format", "json", "--no-session-persistence", "--setting-sources", "project"}, env...)
	var res struct {
		IsError bool   `json:"is_error"`
		Result  string `json:"result"`
	}
	if jerr := json.Unmarshal(out, &res); jerr != nil {
		q.Error = errText(err, jerr)
		return q
	}
	if res.IsError {
		q.Error = firstLine(res.Result)
		return q
	}
	q.Windows, q.Note = parseClaudeUsage(res.Result, q.FetchedAt)
	if len(q.Windows) == 0 {
		q.Error = "no limits in /usage output: " + firstLine(res.Result)
	}
	return q
}

var tierMultiplierRe = regexp.MustCompile(`_(\d+x)$`)

// claudeWindowRe matches one limit of /usage: "Current <label>: <n>% used", then any
// "·"-separated segments, such as progress through the window and its reset time.
var claudeWindowRe = regexp.MustCompile(`^\s*Current ([^:]+):\s*(\d+(?:\.\d+)?)%\s*used\s*(?:·(.*))?$`)

// parseClaudeUsage reads one window per limit line, such as
//
//	Current session: 27% used · 2h 10m of 5h · resets Dec 11, 1:40pm (UTC)
//	Current week (all models): 58% used · day 3 of 7 · resets Dec 16, 9am (UTC)
//	Current week (Fable): 21% used · resets Dec 16, 9am (UTC)
//
// Of the segments after "used" only the reset time is kept; progress ("day 3 of 7") is
// stale by the next fetch. Reading stops at the "What's contributing to your usage?"
// statistics that follow the limits.
func parseClaudeUsage(text string, now time.Time) (windows []Window, note string) {
	for i, line := range strings.Split(text, "\n") {
		if claudeContributionsStart(line) {
			break
		}
		m := claudeWindowRe.FindStringSubmatch(line)
		if m == nil {
			if i == 0 && strings.TrimSpace(line) != "" {
				note = strings.TrimSpace(line)
			}
			continue
		}
		pct, _ := strconv.ParseFloat(m[2], 64)
		name := strings.TrimSpace(m[1])
		w := Window{Name: name, Headline: strings.HasPrefix(name, "week"), UsedPercent: &pct}
		for _, seg := range strings.Split(m[3], "·") {
			seg = strings.TrimSpace(seg)
			if len(seg) > len("resets ") && strings.EqualFold(seg[:len("resets ")], "resets ") {
				w.ResetsText = strings.TrimSpace(seg[len("resets "):])
				w.ResetsAt = parseResetText(w.ResetsText, now)
				break
			}
		}
		windows = append(windows, w)
	}
	return windows, note
}

// claudeContributionsStart tells whether line is the heading of the usage statistics that
// /usage prints after the limits.
func claudeContributionsStart(line string) bool {
	line = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(line), "’", "'"))
	return strings.HasPrefix(line, "what's contributing")
}

// parseResetText reads Claude's reset times: "Dec 14, 10am (UTC)", "3:20am (UTC)",
// "Dec 14 at 10:30am (Europe/Paris)". It returns the next such moment after now.
func parseResetText(s string, now time.Time) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	loc := time.UTC
	if i := strings.LastIndex(s, "("); i >= 0 && strings.HasSuffix(s, ")") {
		l, err := time.LoadLocation(s[i+1 : len(s)-1])
		if err != nil {
			return nil // an unknown zone: better the CLI's own text than a wrong countdown
		}
		loc, s = l, strings.TrimSpace(s[:i])
	}
	s = strings.Replace(s, " at ", ", ", 1)
	s = strings.ToLower(s)
	ref := now.In(loc)
	// Month names match in any case; the layout tokens themselves must stay "Jan".
	for _, layout := range []string{"Jan 2, 3pm", "Jan 2, 3:04pm", "Jan 2 3pm", "Jan 2 3:04pm", "Jan 2"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			t = time.Date(ref.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, loc)
			if t.Before(ref.Add(-24 * time.Hour)) {
				t = t.AddDate(1, 0, 0)
			}
			return &t
		}
	}
	for _, layout := range []string{"3pm", "3:04pm"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			t = time.Date(ref.Year(), ref.Month(), ref.Day(), t.Hour(), t.Minute(), 0, 0, loc)
			if t.Before(ref.Add(-time.Minute)) {
				t = t.AddDate(0, 0, 1)
			}
			return &t
		}
	}
	return nil
}
