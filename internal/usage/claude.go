package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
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
	seen  map[string]*claudeSeen
}

type claudeFile struct {
	tail tailFile
	b    buckets
	keys []string
	last time.Time
}

type claudeSeen struct {
	file string
	t    Totals
}

func newClaudeSource(dir string) *claudeSource {
	return &claudeSource{dir: dir, files: map[string]*claudeFile{}, seen: map[string]*claudeSeen{}}
}

type claudeLine struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	RequestID string    `json:"requestId"`
	Message   *struct {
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
	present := map[string]bool{}
	root := filepath.Join(s.dir, "projects")
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		if info, err := d.Info(); err != nil || info.ModTime().Before(now.Add(-retention)) {
			return nil // nothing in it is recent enough to report
		}
		present[path] = true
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
	for path, f := range s.files {
		if !present[path] {
			s.forget(path, f)
			delete(s.files, path)
		}
	}
	for _, f := range s.files {
		f.b.prune(now)
	}
}

// forget drops what a file contributed, before it is re-read or after it is gone.
func (s *claudeSource) forget(path string, f *claudeFile) {
	for _, k := range f.keys {
		if e := s.seen[k]; e != nil && e.file == path {
			delete(s.seen, k)
		}
	}
	f.keys, f.b, f.last = nil, buckets{}, time.Time{}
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
	u := l.Message.Usage
	t := Totals{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheCreate, Reasoning: u.OutputDetails.Thinking, Requests: 1}
	key := l.Message.ID
	if key == "" {
		key = l.RequestID
	}
	if key != "" {
		prev := s.seen[key]
		if prev == nil {
			s.seen[key] = &claudeSeen{file: path, t: t}
			f.keys = append(f.keys, key)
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
			if prev.file != path {
				// The message belongs to the file that first had it.
				if owner := s.files[prev.file]; owner != nil {
					owner.b.add(l.Timestamp, l.Message.Model, d)
				}
				return
			}
			t = d
		}
	}
	f.b.add(l.Timestamp, l.Message.Model, t)
	if l.Timestamp.After(f.last) {
		f.last = l.Timestamp
	}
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

// claudeAccountInfo is the non-secret part of a Claude Code login.
type claudeAccountInfo struct {
	Plan, Tier, Org string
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
	cfg := filepath.Join(dir, ".claude.json")
	if isDefault {
		cfg = filepath.Join(filepath.Dir(dir), ".claude.json")
	}
	var acct struct {
		OAuthAccount struct {
			OrganizationName string `json:"organizationName"`
			PlanDisplayName  string `json:"planDisplayName"`
		} `json:"oauthAccount"`
	}
	if b, err := os.ReadFile(cfg); err == nil && json.Unmarshal(b, &acct) == nil {
		info.Org = acct.OAuthAccount.OrganizationName
		if acct.OAuthAccount.PlanDisplayName != "" {
			info.Plan = acct.OAuthAccount.PlanDisplayName
		}
	}
	return info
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

// fetchClaudeQuota runs Claude Code's own /usage command for one account. It loads no
// user settings (so no hooks run) and keeps no session on disk.
func fetchClaudeQuota(ctx context.Context, bin, dir string, isDefault bool, now func() time.Time) *Quota {
	q := &Quota{Source: "claude /usage", FetchedAt: now()}
	cmd := exec.CommandContext(ctx, bin, "-p", "/usage", "--output-format", "json", "--no-session-persistence", "--setting-sources", "project")
	cmd.Dir = os.TempDir()
	cmd.Env = cleanEnv()
	if !isDefault {
		cmd.Env = append(cmd.Env, "CLAUDE_CONFIG_DIR="+dir)
	}
	out, err := cmd.Output()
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

var claudeWindowRe = regexp.MustCompile(`^\s*(Current [^:]+):\s*(\d+(?:\.\d+)?)%\s*used(?:\s*·\s*resets\s+(.+?))?\s*$`)

// parseClaudeUsage reads lines like "Current week (all models): 92% used · resets Dec 14, 10am (UTC)".
func parseClaudeUsage(text string, now time.Time) (windows []Window, note string) {
	for i, line := range strings.Split(text, "\n") {
		if i == 0 && strings.TrimSpace(line) != "" && !claudeWindowRe.MatchString(line) {
			note = strings.TrimSpace(line)
			continue
		}
		m := claudeWindowRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		pct, _ := strconv.ParseFloat(m[2], 64)
		w := Window{Name: strings.TrimPrefix(m[1], "Current "), UsedPercent: &pct, ResetsText: m[3]}
		w.ResetsAt = parseResetText(m[3], now)
		windows = append(windows, w)
	}
	return windows, note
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
		if l, err := time.LoadLocation(s[i+1 : len(s)-1]); err == nil {
			loc = l
		}
		s = strings.TrimSpace(s[:i])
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
