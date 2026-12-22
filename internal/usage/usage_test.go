package usage

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var now = time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func appendTo(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
}

func TestParseClaudeUsage(t *testing.T) {
	text := "You are currently using your subscription to power your Claude Code usage\n\n" +
		"Current session: 12% used · resets 3:20am (UTC)\n" +
		"Current week (all models): 92% used · resets Dec 14, 10am (UTC)\n" +
		"Current week (Fable): 76% used\n\nLast 24h · 1587 requests · 9 sessions\n  76%  Start fresh"
	ws, note := parseClaudeUsage(text, now)
	if note != "You are currently using your subscription to power your Claude Code usage" {
		t.Errorf("note = %q", note)
	}
	if len(ws) != 3 {
		t.Fatalf("got %d windows: %+v", len(ws), ws)
	}
	want := []struct {
		name   string
		weekly bool
		pct    float64
		reset  string
	}{
		{"session", false, 12, "2026-12-12T03:20:00Z"}, // 3:20am already passed today
		{"week (all models)", true, 92, "2026-12-14T10:00:00Z"},
		{"week (Fable)", true, 76, ""},
	}
	for i, w := range want {
		got := ws[i]
		if got.Name != w.name || got.Headline != w.weekly || *got.UsedPercent != w.pct {
			t.Errorf("window %d = %s headline=%v %v%%, want %s headline=%v %v%%", i, got.Name, got.Headline, *got.UsedPercent, w.name, w.weekly, w.pct)
		}
		reset := ""
		if got.ResetsAt != nil {
			reset = got.ResetsAt.Format(time.RFC3339)
		}
		if reset != w.reset {
			t.Errorf("window %d resets %q, want %q", i, reset, w.reset)
		}
	}
}

func TestParseResetTextYearWrap(t *testing.T) {
	end := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	got := parseResetText("Jan 2, 9:30am (UTC)", end)
	if got == nil || got.Format(time.RFC3339) != "2027-01-02T09:30:00Z" {
		t.Fatalf("got %v", got)
	}
	if parseResetText("whenever", end) != nil {
		t.Error("unparseable text should give nil")
	}
}

func claudeMsg(id, ts string, in, out, cacheRead int64) string {
	return `{"type":"assistant","timestamp":"` + ts + `","requestId":"req_` + id + `","message":{"id":"msg_` + id + `","model":"claude-opus-5-5","usage":{"input_tokens":` +
		itoa(in) + `,"output_tokens":` + itoa(out) + `,"cache_read_input_tokens":` + itoa(cacheRead) + `,"cache_creation_input_tokens":0}}}` + "\n"
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestClaudeCountsEachMessageOnce(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "projects", "p", "a.jsonl")
	// Two content-block lines of one message (output grows), then another message.
	write(t, a, claudeMsg("1", "2026-12-11T07:00:00Z", 10, 5, 100)+
		claudeMsg("1", "2026-12-11T07:00:01Z", 10, 50, 100)+
		`{"type":"user","message":{"content":"hi"}}`+"\n"+
		claudeMsg("2", "2026-12-11T07:10:00Z", 1, 7, 0))
	s := newClaudeSource(dir)
	s.scan(now)
	tot := s.usage(now).Windows["5h"]
	if tot.Input != 11 || tot.Output != 57 || tot.CacheRead != 100 || tot.Requests != 2 {
		t.Fatalf("after first scan: %+v", tot)
	}
	// A resumed session copies message 1 into a new file; an appended line adds message 3.
	write(t, filepath.Join(dir, "projects", "p", "b.jsonl"), claudeMsg("1", "2026-12-11T07:00:01Z", 10, 50, 100))
	appendTo(t, a, claudeMsg("3", "2026-12-11T07:20:00Z", 2, 3, 0))
	s.scan(now)
	tot = s.usage(now).Windows["5h"]
	if tot.Input != 13 || tot.Output != 60 || tot.Requests != 3 {
		t.Fatalf("after second scan: %+v", tot)
	}
	// Removing a file drops what it counted; a copy that was skipped while the original
	// existed is not counted again (only matters if a recent transcript is deleted).
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	s.scan(now)
	if tot = s.usage(now).Windows["5h"]; tot.Requests != 0 {
		t.Fatalf("after removing the file: %+v", tot)
	}
}

func TestClaudeSkipsOldAndSynthetic(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "projects", "p", "a.jsonl"),
		strings.Replace(claudeMsg("1", "2026-12-11T07:00:00Z", 1, 1, 0), "claude-opus-5-5", "<synthetic>", 1)+
			claudeMsg("2", "2026-10-01T07:00:00Z", 1, 1, 0))
	s := newClaudeSource(dir)
	s.scan(now)
	u := s.usage(now)
	if u.Windows["30d"].Requests != 0 {
		t.Fatalf("expected nothing counted, got %+v", u.Windows["30d"])
	}
}

func codexEvent(ts string, total, totalIn, last, lastIn, lastCached, lastOut int64) string {
	return `{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":` + itoa(totalIn) +
		`,"output_tokens":1,"total_tokens":` + itoa(total) + `},"last_token_usage":{"input_tokens":` + itoa(lastIn) + `,"cached_input_tokens":` + itoa(lastCached) +
		`,"output_tokens":` + itoa(lastOut) + `,"reasoning_output_tokens":2,"total_tokens":` + itoa(last) + `}},` +
		`"rate_limits":{"primary":{"used_percent":40,"window_minutes":300,"resets_at":1797062400},"secondary":{"used_percent":98,"window_minutes":10080,"resets_at":1765000000},"credits":{"has_credits":true,"unlimited":false,"balance":"62500.0000"},"plan_type":"pro"}}}` + "\n"
}

func TestCodexUsageAndQuota(t *testing.T) {
	dir := t.TempDir()
	ctx := `{"timestamp":"2026-12-11T07:00:00Z","type":"turn_context","payload":{"model":"gpt-6.2-astra"}}` + "\n"
	write(t, filepath.Join(dir, "sessions", "2026", "12", "11", "rollout-a.jsonl"), ctx+
		codexEvent("2026-12-11T07:01:00Z", 120, 100, 120, 100, 80, 20)+
		codexEvent("2026-12-11T07:01:00Z", 120, 100, 120, 100, 80, 20)+ // repeated event
		codexEvent("2026-12-11T07:02:00Z", 300, 250, 180, 150, 100, 30))
	// A resumed session replays the first event into another file.
	write(t, filepath.Join(dir, "sessions", "2026", "12", "11", "rollout-b.jsonl"), ctx+codexEvent("2026-12-11T07:01:00Z", 120, 100, 120, 100, 80, 20))
	s := newCodexSource(dir)
	s.scan(now)
	tot := s.usage(now).Windows["5h"]
	if tot.Input != 70 || tot.CacheRead != 180 || tot.Output != 50 || tot.Requests != 2 {
		t.Fatalf("usage = %+v", tot)
	}
	if m := s.usage(now).Models7d; len(m) != 1 || m[0].Model != "gpt-6.2-astra" {
		t.Fatalf("models = %+v", m)
	}
	q := s.quota(now)
	if q.Plan != "pro" || q.Credits != "62500" || len(q.Windows) != 2 {
		t.Fatalf("quota = %+v", q)
	}
	if q.Windows[0].Name != "5-hour" || q.Windows[0].Headline || *q.Windows[0].UsedPercent != 40 || q.Windows[0].ResetsAt == nil {
		t.Errorf("5-hour window = %+v", q.Windows[0])
	}
	// The weekly window's reset time is in the past, so it has reset since the snapshot.
	if w := q.Windows[1]; w.Name != "week" || !w.Headline || *w.UsedPercent != 0 || w.ResetsAt != nil || w.Detail == "" {
		t.Errorf("week window = %+v", w)
	}
}

func TestKiroCredits(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "sessions", "cli", "s.json"), `{"session_state":{"conversation_metadata":{"user_turn_metadatas":[
		{"end_timestamp":"2026-12-11T06:00:00Z","model":"claude-opus-5.5","total_request_count":3,"metering_usage":[{"value":0.25,"unit":"credit"},{"value":0.5,"unit":"credit"}]},
		{"end_timestamp":"2026-12-11T07:00:00Z","model":"claude-opus-5.5","total_request_count":1,"metering_usage":[{"value":1,"unit":"credit"}]}]}}}`)
	write(t, filepath.Join(dir, "sessions", "cli", "partial.json"), `{"session_state":`)
	s := newKiroSource(dir)
	s.scan(now)
	u := s.usage(now)
	if u.Unit != "credits" || u.Windows["5h"].Credits != 1.75 || u.Windows["5h"].Requests != 4 || u.Files != 1 {
		t.Fatalf("usage = %+v files=%d", u.Windows["5h"], u.Files)
	}
}

func TestAntigravityWindows(t *testing.T) {
	var u agyUsage
	raw := `{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini Models","buckets":[
		{"id":"gemini-weekly","name":"Headline Limit Remaining","description":"You have hit your weekly limit.","window":"weekly","remaining_fraction":0,"reset_time":"2026-12-14T03:25:36Z"},
		{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h"}]}]}}}`
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatal(err)
	}
	ws := antigravityWindows(u)
	if len(ws) != 2 {
		t.Fatalf("windows = %+v", ws)
	}
	if ws[0].Name != "Gemini Models · week" || !ws[0].Headline || *ws[0].UsedPercent != 100 || ws[0].Detail != "You have hit your weekly limit." || ws[0].ResetsAt == nil {
		t.Errorf("weekly = %+v", ws[0])
	}
	if ws[1].Name != "Gemini Models · 5-hour" || ws[1].Headline || ws[1].UsedPercent != nil || ws[1].Detail != "not in effect" {
		t.Errorf("5-hour = %+v", ws[1])
	}
}

func TestDiscoverAccounts(t *testing.T) {
	home := t.TempDir()
	for _, d := range []string{".claude", ".claude-company", ".codex", ".kiro"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := filepath.Join(home, "config.toml")
	write(t, cfg, `
[session.custom_agents]
kiro-opus = "kiro-cli"
claude-company = "claude"   # second login

[session.agent_detect_as]
claude-company = "claude"

[session.agent_config_dir]
claude-company = "~/.claude-company"
"missing" = "~/.nope"
`)
	noBins(t)
	t.Setenv("CODEX_HOME", "")
	var ids []string
	for _, s := range specsOf(t, home, cfg) {
		ids = append(ids, s.id+":"+s.agent)
	}
	if got := strings.Join(ids, ","); got != "claude:claude,claude-company:claude,codex:codex,kiro:kiro" {
		t.Fatalf("accounts = %s", got)
	}
}

func TestTailFileLinesAndReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.jsonl")
	write(t, path, "a\nb")
	tf := tailFile{path: path}
	var got []string
	collect := func(l []byte) { got = append(got, string(l)) }
	if _, err := tf.read(collect); err != nil {
		t.Fatal(err)
	}
	appendTo(t, path, "c\nd\n")
	tf.read(collect)
	if strings.Join(got, ",") != "a,bc,d" {
		t.Fatalf("lines = %v", got)
	}
	write(t, path, "x\n") // shorter: rewritten
	got = nil
	reset, _ := tf.read(collect)
	if !reset || strings.Join(got, ",") != "x" {
		t.Fatalf("reset=%v lines=%v", reset, got)
	}
}

func TestPlanLabel(t *testing.T) {
	for _, c := range []struct{ plan, tier, want string }{
		{"max", "default_claude_max_20x", "Max 20x"},
		{"team", "default_claude_max_5x", "Team"},
		{"Ultra", "", "Ultra"},
		{"", "x", ""},
	} {
		if got := planLabel(c.plan, c.tier); got != c.want {
			t.Errorf("planLabel(%q,%q) = %q, want %q", c.plan, c.tier, got, c.want)
		}
	}
}

func TestPendingQuotaBeforeFirstFetch(t *testing.T) {
	s := &Service{opt: Options{Now: func() time.Time { return now }}}
	s.accounts = []*account{
		{info: Account{ID: "a"}, fetch: func(context.Context) *Quota { return &Quota{} }},
		{info: Account{ID: "b"}, note: "no allowance recorded"},
		{info: Account{ID: "c"}},
	}
	s.rebuildLocked()
	acc := s.report.Accounts
	if acc[0].Quota == nil || acc[0].Quota.Source != "pending" {
		t.Errorf("a: %+v", acc[0].Quota)
	}
	if acc[1].Quota == nil || acc[1].Quota.Note != "no allowance recorded" {
		t.Errorf("b: %+v", acc[1].Quota)
	}
	if acc[2].Quota != nil {
		t.Errorf("c: %+v", acc[2].Quota)
	}
}

func TestFirstLineKeepsCharactersWhole(t *testing.T) {
	long := strings.Repeat("a", 299) + "é and more"
	got := firstLine(long + "\nsecond line")
	if !utf8.ValidString(got) || got != strings.Repeat("a", 299)+"…" {
		t.Fatalf("firstLine = %q", got)
	}
	if got := firstLine("  one\ntwo"); got != "one" {
		t.Fatalf("firstLine = %q", got)
	}
}

func TestCodexAccountBillingFollowsLogin(t *testing.T) {
	noBins(t)
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	dir := filepath.Join(home, ".codex")
	auth := filepath.Join(dir, "auth.json")
	write(t, auth, `{"auth_mode":"chatgpt","tokens":{"access_token":"never-return-this"}}`)
	write(t, filepath.Join(dir, "sessions", "rollout-a.jsonl"),
		codexEvent("2026-12-11T07:01:00Z", 120, 100, 120, 100, 80, 20))
	s := New(Options{Home: home, AOEConfig: filepath.Join(home, "missing.toml"), Now: func() time.Time { return now }})
	s.scan()
	acc := s.Report().Accounts[0]
	if acc.Label != "Codex · Subscription (Pro)" || acc.Quota.Billing != "subscription" ||
		acc.Quota.Credits != "62500" || len(acc.Quota.Windows) != 2 {
		t.Fatalf("subscription: %q %+v", acc.Label, acc.Quota)
	}
	write(t, auth, `{"auth_mode":"apikey","OPENAI_API_KEY":"never-return-this"}`)
	s.scan()
	acc = s.Report().Accounts[0]
	if acc.Label != "Codex · API" || acc.Quota.Billing != "api" || acc.Quota.Plan != "" ||
		acc.Quota.Credits != "" || len(acc.Quota.Windows) != 0 || acc.Quota.Error != "" || acc.Quota.Note == "" {
		t.Fatalf("API account inherited a plan or reported an error: %q %+v", acc.Label, acc.Quota)
	}
	if acc.Usage.Windows["24h"].Requests != 1 {
		t.Fatal("missing local token usage")
	}
	data, err := json.Marshal(s.Report())
	if err != nil || strings.Contains(string(data), "never-return-this") {
		t.Fatal("invalid report or leaked credentials")
	}
}

func TestCodexAPICacheWritesArePartOfInput(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "auth.json"), `{"auth_mode":"apikey"}`)
	write(t, filepath.Join(dir, "sessions", "rollout-api.jsonl"),
		`{"timestamp":"2026-12-11T07:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":11079,"cache_write_input_tokens":11076,"output_tokens":24,"total_tokens":11103}},"rate_limits":null}}`+"\n")
	src := newCodexSource(dir)
	src.scan(now)
	if q := src.quota(now); q.Billing != "api" || q.Error != "" {
		t.Fatalf("API login without rate limits: %+v", q)
	}
	u := src.usage(now).Windows["24h"]
	if u.CacheWrite != 11076 || u.Input+u.Output+u.CacheRead+u.CacheWrite != 11103 {
		t.Fatalf("cache writes counted twice: %+v", u)
	}
}

func TestAPICardsAndCatalog(t *testing.T) {
	noBins(t)
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	cfg := filepath.Join(home, "config.toml")
	write(t, cfg, `[session.agent_config_dir]
codex-api = "~/.codex-api"
[session.agent_detect_as]
codex-api = "codex"
`)
	write(t, filepath.Join(home, ".codex-api", "auth.json"), `{"auth_mode":"apikey"}`)
	s := New(Options{Home: home, AOEConfig: cfg, Now: func() time.Time { return now }})
	accounts := s.Report().Accounts
	if len(accounts) != 1 || accounts[0].Detail != "" || accounts[0].Label != "Codex · API" || accounts[0].Quota.Billing != "api" {
		t.Fatalf("expected one API card without a repeated name on startup: %+v", accounts)
	}
	file := filepath.Join(home, ".local", "state", "remote-dev-desktop", "bedrock-catalog.json")
	write(t, file, `{"region":"us-east-1","anthropic_models":16,"checked_at":"2026-12-11T07:00:00Z","secret":"never-include-this"}`)
	s.scan()
	s.scan()
	accounts = s.Report().Accounts
	if len(accounts) != 2 || accounts[1].Agent != "bedrock" || accounts[1].Detail != "us-east-1" ||
		accounts[1].Quota.Billing != "api" || !strings.Contains(accounts[1].Quota.Note, "16 Anthropic") ||
		accounts[1].Usage != nil || accounts[1].Quota.AsOf == nil || !accounts[1].Quota.AsOf.Equal(now.Add(-time.Hour)) {
		t.Fatalf("unexpected catalog snapshot: %+v", accounts)
	}
	data, err := json.Marshal(s.Report())
	if err != nil || strings.Contains(string(data), "never-include-this") {
		t.Fatal("unexpected snapshot data in report")
	}
	write(t, file, `{"personal_default":true,"region":"us-east-1","anthropic_models":16,"checked_at":"2026-12-11T07:00:00Z"}`)
	s.scan()
	personal := s.Report().Accounts[1]
	if personal.Detail != "Personal AWS" || personal.Tool != "bedrock" || personal.Quota.Profile != "default" || personal.Quota.Region != "us-east-1" {
		t.Fatalf("missing personal Bedrock context: %+v", personal)
	}
	write(t, file, `{"region":"invalid"}`)
	s.scan()
	if len(s.Report().Accounts) != 1 {
		t.Fatal("malformed catalog should be omitted")
	}
}

func TestBedrockAccess(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, ".local/state/remote-dev-desktop/bedrock-catalog.json")
	const base = `{"region":"us-east-1","anthropic_models":0,"checked_at":"2026-12-11T07:00:00Z","can_refresh":true,`
	const connected = `"connection":"connected","credits":{"aws_usd":"10.00","bedrock_usd":"5.00","grant":"private"},"models":[{"name":"Model","id":"p.model","status":"Inference profile","profiles":["us.p.model"],"account":"private"}]}`
	write(t, file, base+connected)
	if a := bedrockCatalog(home); a.Bedrock.CanRefresh || a.Bedrock.Credits != nil {
		t.Fatal("unexpected personal features on plain snapshot")
	}
	write(t, file, base+`"personal_default":true,`+connected)
	if bedrockCatalog(home).Bedrock.CanRefresh {
		t.Fatal("refresh needs an installed service")
	}
	write(t, filepath.Join(home, ".config/systemd/user/desktop-bedrock-check.service"), "")
	a := bedrockCatalog(home)
	b := a.Bedrock
	if !b.CanRefresh || b.Connection != "connected" || len(b.Catalog) != 1 ||
		b.Catalog[0].Profiles[0] != "us.p.model" || b.Credits.Bedrock != "5.00" {
		t.Fatalf("missing status details %+v", b)
	}
	if data, err := json.Marshal(a); err != nil || strings.Contains(string(data), "private") {
		t.Fatal("private fields in status")
	}
	write(t, file, base+`"personal_default":true,"connection":"failed"}`)
	if b := bedrockCatalog(home).Bedrock; b.Connection != "failed" || !b.CanRefresh || b.Catalog != nil {
		t.Fatal("failed check should still allow retry")
	}
	write(t, file, base+`"connection":"connected"}`)
	if bedrockCatalog(home) != nil {
		t.Fatal("missing model data should not indicate success")
	}
}

func TestBedrockAvailableOnly(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, ".local/state/remote-dev-desktop/bedrock-catalog.json")
	const prefix = `{"region":"us-east-1","anthropic_models":1,"checked_at":"2026-12-11T07:00:00Z","connection":"connected","models":[`
	const blocked = `
		{"id":"denied","status":"No active agreement","profiles":["us.denied"]},
		{"id":"unknown","status":"Check incomplete"},
		{"id":"missing","status":"Inference profile"},
		{"id":"provisioned","status":"Provisioned only"}`
	write(t, file, prefix+blocked+`]}`)
	if a := bedrockCatalog(home); a == nil || a.Bedrock.Connection != "connected" || len(a.Bedrock.Catalog) != 0 {
		t.Fatal("a connected catalog can have no available models")
	}
	write(t, file, prefix+blocked+`,
		{"id":"direct","status":"On demand"},
		{"id":"routed","status":"Inference profile","profiles":["us.routed"]}]}`)
	models := bedrockCatalog(home).Bedrock.Catalog
	if len(models) != 2 || models[0].ID != "direct" || models[1].ID != "routed" {
		t.Fatalf("unexpected available models: %+v", models)
	}
}
