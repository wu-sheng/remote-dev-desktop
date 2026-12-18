package usage

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readAll(t *testing.T, tf *tailFile) (lines []string, reset bool) {
	t.Helper()
	reset, err := tf.read(func(l []byte) { lines = append(lines, string(l)) })
	if err != nil {
		t.Fatal(err)
	}
	return lines, reset
}

func TestTailFileSkipsOversizedLineEndingInLaterRead(t *testing.T) {
	old := maxLine
	maxLine = 10
	defer func() { maxLine = old }()
	path := filepath.Join(t.TempDir(), "f.jsonl")
	write(t, path, "abcdef") // fits so far
	tf := tailFile{path: path}
	if got, _ := readAll(t, &tf); len(got) != 0 {
		t.Fatalf("partial line delivered: %q", got)
	}
	appendTo(t, path, "ghijkl\nok\n") // the line ends at 12 bytes, over the limit
	if got, _ := readAll(t, &tf); strings.Join(got, ",") != "ok" {
		t.Fatalf("lines = %q", got)
	}
}

func TestTailFileNoticesRewriteInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.jsonl")
	write(t, path, "a\nb\n")
	tf := tailFile{path: path}
	readAll(t, &tf)
	// Truncated and rewritten on the same inode, longer than before.
	if err := os.WriteFile(path, []byte("x\ny\nz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, reset := readAll(t, &tf)
	if !reset || strings.Join(got, ",") != "x,y,z" {
		t.Fatalf("reset=%v lines=%q", reset, got)
	}
	appendTo(t, path, "w\n") // a plain append is not a rewrite
	if got, reset := readAll(t, &tf); reset || strings.Join(got, ",") != "w" {
		t.Fatalf("reset=%v lines=%q", reset, got)
	}
}

func TestBucketsKeepStraddlingHourAndIgnoreFuture(t *testing.T) {
	at := time.Date(2026, 12, 11, 8, 30, 0, 0, time.UTC)
	b := buckets{}
	b.add(at.Add(-retention).Add(-20*time.Minute), "m", Totals{Requests: 1}) // its hour ends after the cutoff
	b.add(at.Add(-retention).Add(-80*time.Minute), "m", Totals{Requests: 1}) // its hour ended before it
	b.add(at.Add(2*time.Hour), "m", Totals{Requests: 1})                     // dated in the future
	b.prune(at)
	u := summarize(at, "tokens", []buckets{b}, time.Time{})
	if u.Windows["30d"].Requests != 1 || u.Windows["5h"].Requests != 0 {
		t.Fatalf("windows = %+v", u.Windows)
	}
}

func TestCodexIndependentCallsWithEqualSizesBothCount(t *testing.T) {
	dir := t.TempDir()
	day := filepath.Join(dir, "sessions", "2026", "12", "11")
	// Same running total, input, output and call size; only the cached share differs.
	write(t, filepath.Join(day, "rollout-a.jsonl"), codexEvent("2026-12-11T07:01:00Z", 120, 100, 120, 100, 80, 20))
	write(t, filepath.Join(day, "rollout-b.jsonl"), codexEvent("2026-12-11T07:30:00Z", 120, 100, 120, 100, 60, 20))
	s := newCodexSource(dir)
	s.scan(now)
	if r := s.usage(now).Windows["24h"].Requests; r != 2 {
		t.Fatalf("requests = %d, want 2", r)
	}
}

func TestCodexSnapshotGoesWithItsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions", "2026", "12", "11", "rollout-a.jsonl")
	write(t, path, codexEvent("2026-12-11T07:01:00Z", 120, 100, 120, 100, 80, 20))
	s := newCodexSource(dir)
	s.scan(now)
	if q := s.quota(now); q.Plan != "pro" {
		t.Fatalf("quota = %+v", q)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.scan(now)
	if q := s.quota(now); q.Error == "" || q.Plan != "" {
		t.Fatalf("a deleted rollout's snapshot is still served: %+v", q)
	}
}

func TestCodexCreditOnlySnapshotIsUsed(t *testing.T) {
	dir := t.TempDir()
	credits := `{"timestamp":"2026-12-11T07:40:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"credits":{"has_credits":true,"unlimited":false,"balance":"100.5000"},"plan_type":"pro"}}}` + "\n"
	write(t, filepath.Join(dir, "sessions", "2026", "12", "11", "rollout-a.jsonl"),
		codexEvent("2026-12-11T07:01:00Z", 120, 100, 120, 100, 80, 20)+credits)
	s := newCodexSource(dir)
	s.scan(now)
	if q := s.quota(now); q.Credits != "100.5" {
		t.Fatalf("credits = %q", q.Credits)
	}
}

func TestClaudeRenamedTranscriptKeepsItsUsage(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "p")
	write(t, filepath.Join(proj, "a.jsonl"), claudeMsg("1", "2026-12-11T07:00:00Z", 10, 5, 0))
	s := newClaudeSource(dir)
	s.scan(now)
	if err := os.Rename(filepath.Join(proj, "a.jsonl"), filepath.Join(proj, "b.jsonl")); err != nil {
		t.Fatal(err)
	}
	s.scan(now)
	if w := s.usage(now).Windows["24h"]; w.Requests != 1 || w.Input != 10 {
		t.Fatalf("after rename: %+v", w)
	}
}

func TestClaudeDedupStateExpires(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "projects", "p", "a.jsonl"),
		claudeMsg("old", now.Add(-retention-time.Hour).Format(time.RFC3339), 1, 1, 0)+claudeMsg("new", "2026-12-11T07:00:00Z", 1, 1, 0))
	s := newClaudeSource(dir)
	s.scan(now)
	if len(s.seen) != 1 {
		t.Fatalf("records older than the window are kept: %d", len(s.seen))
	}
	s.scan(now.Add(retention + 2*time.Hour))
	if len(s.seen) != 0 {
		t.Fatalf("expired records are kept: %d", len(s.seen))
	}
}

func TestQuotaKeepsGoodNumbersThroughRepeatedFailures(t *testing.T) {
	pct := 42.0
	results := []*Quota{
		{Source: "x", FetchedAt: now, Windows: []Window{{Name: "week", UsedPercent: &pct}}},
		{Source: "x", Error: "first failure"},
		{Source: "x", Error: "second failure"},
	}
	i := 0
	s := &Service{opt: Options{Now: func() time.Time { return now }, QuotaEvery: time.Minute, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	a := &account{spec: accountSpec{id: "x"}, info: Account{ID: "x"}, fetch: func(context.Context) *Quota { q := results[i]; i++; return q }}
	s.accounts = []*account{a}
	for range results {
		s.mu.Lock()
		a.nextQuota = time.Time{}
		s.mu.Unlock()
		s.startQuotas(context.Background())
		for {
			s.mu.RLock()
			busy := a.fetching
			s.mu.RUnlock()
			if !busy {
				break
			}
			time.Sleep(time.Millisecond)
		}
	}
	q := s.Report().Accounts[0].Quota
	if len(q.Windows) != 1 || *q.Windows[0].UsedPercent != 42 || q.Error != "second failure" {
		t.Fatalf("quota = %+v", q)
	}
}

func TestNewPublishesAccountsAndPicksUpNewOnes(t *testing.T) {
	home := t.TempDir()
	noBins(t)
	t.Setenv("CODEX_HOME", "")
	if err := os.MkdirAll(filepath.Join(home, ".kiro"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(home, "aoe", "config.toml")
	write(t, cfg, "")
	s := New(Options{Home: home, AOEConfig: cfg, Now: func() time.Time { return now }, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if acc := s.Report().Accounts; len(acc) != 1 || acc[0].ID != "kiro" {
		t.Fatalf("before the first scan: %+v", acc)
	}
	// A second Claude Code login registered in aoe later, then its plan changes.
	write(t, filepath.Join(home, ".claude-work", ".credentials.json"), `{"claudeAiOauth":{"subscriptionType":"pro"}}`)
	write(t, cfg, "[session.agent_detect_as]\nclaude-work = \"claude\"\n[session.agent_config_dir]\nclaude-work = \"~/.claude-work\"\n")
	s.scan()
	acc := s.Report().Accounts
	if len(acc) != 2 || acc[0].ID != "claude-work" || acc[0].Label != "Claude · Pro" {
		t.Fatalf("after registering: %+v", acc)
	}
	write(t, filepath.Join(home, ".claude-work", ".credentials.json"), `{"claudeAiOauth":{"subscriptionType":"max","rateLimitTier":"default_claude_max_5x"}}`)
	s.scan()
	if l := s.Report().Accounts[0].Label; l != "Claude · Max 5x" {
		t.Fatalf("after a new login: %q", l)
	}
}

func TestReadTOMLStringsCommentsAndLiterals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	write(t, path, "[session.agent_config_dir] # per-tool logins\nwork = '~/.claude-work' # literal\n\"quoted\" = \"a\\tb\"\n")
	tables, err := readTOMLStrings(path)
	if err != nil {
		t.Fatal(err)
	}
	got := tables["session.agent_config_dir"]
	if got["work"] != "~/.claude-work" || got["quoted"] != "a\tb" {
		t.Fatalf("table = %#v", got)
	}
}

func TestDiscoverAccountsKeepsIDsUniqueAndPathsAbsolute(t *testing.T) {
	home := t.TempDir()
	noBins(t)
	t.Setenv("CODEX_HOME", "")
	for _, d := range []string{".claude", "alt", "other"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := filepath.Join(home, "config.toml")
	write(t, cfg, `[session.agent_detect_as]
claude = "claude"
alt = "claude"
[session.agent_config_dir]
claude = "~/.claude"
alt = "alt"
`)
	var got []string
	for _, s := range specsOf(t, home, cfg) {
		got = append(got, s.id+"="+s.dir)
	}
	want := "claude=" + filepath.Join(home, ".claude") + ",alt=" + filepath.Join(home, "alt")
	if strings.Join(got, ",") != want {
		t.Fatalf("accounts = %v, want %s", got, want)
	}
	write(t, cfg, "[session.agent_detect_as]\nclaude = \"claude\"\n[session.agent_config_dir]\nclaude = \"~/other\"\n")
	got = nil
	for _, s := range specsOf(t, home, cfg) {
		got = append(got, s.id)
	}
	if strings.Join(got, ",") != "claude,claude:other" {
		t.Fatalf("ids = %v", got)
	}
}

func TestParseResetTextUnknownZone(t *testing.T) {
	if parseResetText("Dec 14, 10am (Mars/Olympus_Mons)", now) != nil {
		t.Fatal("an unknown zone should give no computed time")
	}
}

// specsOf discovers the accounts and fails the test on a config error.
func specsOf(t *testing.T, home, cfg string) []accountSpec {
	t.Helper()
	specs, err := discoverAccounts(home, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return specs
}

// noBins hides the CLIs installed on this machine from account discovery.
func noBins(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", "")
	old := extraBinDirs
	extraBinDirs = func(string) []string { return nil }
	t.Cleanup(func() { extraBinDirs = old })
}

// A CLI that leaves a background process holding its output open does not hold up the run.
func TestRunInDoesNotWaitForInheritedPipes(t *testing.T) {
	old := waitDelay
	waitDelay = 100 * time.Millisecond
	t.Cleanup(func() { waitDelay = old })
	bin := filepath.Join(t.TempDir(), "cli")
	write(t, bin, "#!/bin/sh\necho ok\nsleep 5 &\n")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	out, _ := runCLI(context.Background(), bin, nil)
	if took := time.Since(start); string(out) != "ok\n" || took > 3*time.Second {
		t.Fatalf("out = %q after %v", out, took)
	}
}

// Run returns only once the quota runs it started have finished: when the server stops, a run
// may still be tidying up after its CLI.
func TestRunWaitsForQuotaRuns(t *testing.T) {
	started, finished := make(chan struct{}), make(chan struct{})
	s := &Service{opt: Options{Home: t.TempDir(), AOEConfig: t.TempDir(), ScanEvery: time.Hour, QuotaEvery: time.Hour,
		Now: time.Now, Logger: quiet()}}
	s.accounts = []*account{{spec: accountSpec{id: "x"}, info: Account{ID: "x"}, fetch: func(ctx context.Context) *Quota {
		close(started)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond) // tidying up after ctx ended
		close(finished)
		return &Quota{Error: "stopped"}
	}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	<-started
	cancel()
	<-done
	select {
	case <-finished:
	default:
		t.Fatal("Run returned before its quota run finished")
	}
}

func TestModels7dMostRecentlyUsedFirst(t *testing.T) {
	dir := t.TempDir()
	at := now.Add(30 * time.Minute) // 7 days ago falls inside an hour: 2026-12-04T08:30Z
	as := func(model, s string) string { return strings.Replace(s, "claude-opus-5-5", model, 1) }
	write(t, filepath.Join(dir, "projects", "p", "a.jsonl"),
		claudeMsg("1", "2026-12-04T09:30:00Z", 9000, 9000, 0)+ // most tokens, early in the week
			claudeMsg("2", "2026-12-11T07:40:00Z", 1, 1, 0)+
			claudeMsg("3", "2026-12-11T07:10:00Z", 1, 1, 0)+ // written later, used earlier
			as("claude-fable-5-1", claudeMsg("4", "2026-12-09T10:00:00Z", 5000, 5000, 0))+
			as("claude-sonnet-5-5", claudeMsg("5", "2026-12-04T08:10:00Z", 1, 1, 0))+ // 7 days 20 min ago, in an hour still counted
			as("claude-opus-4-8", claudeMsg("7", "2026-12-04T08:40:00Z", 1, 1, 0))) // 6 days 23 h 50 min ago, same hour
	write(t, filepath.Join(dir, "projects", "p", "b.jsonl"),
		as("claude-haiku-5-5", claudeMsg("6", "2026-12-10T12:00:00Z", 1, 1, 0)))
	s := newClaudeSource(dir)
	s.scan(at)
	u := s.usage(at)
	var got []string
	var listed int64
	for _, m := range u.Models7d {
		got = append(got, m.Model+"@"+m.LastUsed.Format(time.RFC3339))
		listed += m.Requests
	}
	want := "claude-opus-5-5@2026-12-11T07:40:00Z,claude-haiku-5-5@2026-12-10T12:00:00Z,claude-fable-5-1@2026-12-09T10:00:00Z,claude-opus-4-8@2026-12-04T08:40:00Z"
	if strings.Join(got, ",") != want {
		t.Fatalf("models_7d = %v, want %s", got, want)
	}
	// The 7-day total is what the listed models add up to; the 30-day total keeps the hour.
	if w := u.Windows["7d"].Requests; w != listed || w != 6 {
		t.Fatalf("7d requests = %d, listed models = %d, want 6", w, listed)
	}
	if w := u.Windows["30d"].Requests; w != 7 {
		t.Fatalf("30d requests = %d, want 7", w)
	}
}

func TestModelHourJudgedAcrossFiles(t *testing.T) {
	// One model's requests in the hour that straddles the 7-day cutoff (08:30Z) count alike
	// whether they share a transcript or are split between two.
	at := now.Add(30 * time.Minute)
	early, late := claudeMsg("1", "2026-12-04T08:10:00Z", 1, 1, 0), claudeMsg("2", "2026-12-04T08:40:00Z", 1, 1, 0)
	one, two := t.TempDir(), t.TempDir()
	write(t, filepath.Join(one, "projects", "p", "a.jsonl"), early+late)
	write(t, filepath.Join(two, "projects", "p", "a.jsonl"), early)
	write(t, filepath.Join(two, "projects", "p", "b.jsonl"), late)
	for _, dir := range []string{one, two} {
		s := newClaudeSource(dir)
		s.scan(at)
		if w := s.usage(at).Windows["7d"].Requests; w != 2 {
			t.Fatalf("%s: 7d requests = %d, want 2", dir, w)
		}
	}
}
