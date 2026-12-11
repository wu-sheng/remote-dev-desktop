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

func TestTailFileNoticesSameSizeRewrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.jsonl")
	tail := strings.Repeat("z", 100) + "\n" // longer than the remembered bytes, so they match
	write(t, path, strings.Repeat("a", 100)+"\n"+tail)
	tf := tailFile{path: path}
	readAll(t, &tf)
	write(t, path, strings.Repeat("b", 100)+"\n"+tail) // same size, same last bytes
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	got, reset := readAll(t, &tf)
	if !reset || len(got) != 2 || got[0][0] != 'b' {
		t.Fatalf("reset=%v lines=%d", reset, len(got))
	}
}

func TestClaudeColdReadKeepsStraddlingHour(t *testing.T) {
	at := now.Add(30 * time.Minute) // the retention cutoff falls inside an hour
	dir := t.TempDir()
	write(t, filepath.Join(dir, "projects", "p", "a.jsonl"),
		claudeMsg("1", at.Add(-retention-20*time.Minute).Format(time.RFC3339), 10, 5, 0))
	s := newClaudeSource(dir)
	s.scan(at)
	if w := s.usage(at).Windows["30d"]; w.Requests != 1 {
		t.Fatalf("a record in the hour the buckets keep was skipped: %+v", w)
	}
}

func TestClaudeReplacedFileWithArchiveSortingFirst(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "p")
	write(t, filepath.Join(proj, "a.jsonl"), claudeMsg("1", "2026-12-11T07:00:00Z", 10, 5, 0))
	s := newClaudeSource(dir)
	s.scan(now)
	// The transcript is archived under a name read first, and a new file takes its path.
	if err := os.Rename(filepath.Join(proj, "a.jsonl"), filepath.Join(proj, "0-archive.jsonl")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(proj, "a.jsonl"), claudeMsg("2", "2026-12-11T07:10:00Z", 20, 5, 0))
	s.scan(now)
	if w := s.usage(now).Windows["24h"]; w.Requests != 2 || w.Input != 30 {
		t.Fatalf("usage = %+v", w)
	}
}

func TestClaudeGrownCopyCountsForTheOriginalSession(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "p")
	write(t, filepath.Join(proj, "sA.jsonl"), claudeLineAt(t, "X", now.Add(-5*time.Minute), "sA", "/w/app", "cli", 10, 5))
	// A fork copies the message and carries more of its output.
	write(t, filepath.Join(proj, "sB.jsonl"), claudeLineAt(t, "X", now.Add(-5*time.Minute), "sB", "/w/app", "cli", 10, 9))
	s := newClaudeSource(dir)
	s.scan(now)
	if w := s.usage(now).Windows["24h"]; w.Requests != 1 || w.Output != 9 {
		t.Fatalf("usage = %+v", w)
	}
	act := summarizeActive(now, s.recent(now), nil, Watch{})
	if len(act.Sessions) != 1 || act.Sessions[0].Output != 9 || act.Sessions[0].Requests != 1 {
		t.Fatalf("sessions = %+v", act.Sessions)
	}
}

func TestActiveWindowLeavesOutFutureEvents(t *testing.T) {
	evs := []recentEvent{
		{at: now.Add(30 * time.Second), session: "soon", t: Totals{Requests: 1}},
		{at: now.Add(10 * time.Minute), session: "later", t: Totals{Requests: 1}},
	}
	act := summarizeActive(now, evs, nil, Watch{})
	if len(act.Sessions) != 1 || act.Sessions[0].Via != "outside aoe" || !act.Sessions[0].Last.Equal(evs[0].at) {
		t.Fatalf("sessions = %+v", act.Sessions)
	}
}

func TestAOEIndexKeepsLastGoodProfile(t *testing.T) {
	aoeDir := t.TempDir()
	cfg := writeAOESessions(t, aoeDir)
	var x aoeIndex
	if x.read(cfg)["sA"].id != "aoe1" {
		t.Fatal("first read")
	}
	sessions := filepath.Join(aoeDir, "profiles", "main", "sessions.json")
	write(t, sessions, `[{"id": "aoe1", "ti`) // caught mid-write
	if x.read(cfg)["sA"].id != "aoe1" {
		t.Fatal("a half-written profile dropped its sessions")
	}
	if err := os.RemoveAll(filepath.Dir(sessions)); err != nil {
		t.Fatal(err)
	}
	if idx := x.read(cfg); len(idx) != 0 {
		t.Fatalf("a removed profile is kept: %+v", idx)
	}
}

func TestCodexSnapshotWithoutCreditsKeepsEarlierOne(t *testing.T) {
	dir := t.TempDir()
	noCredits := `{"timestamp":"2026-12-11T07:40:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"credits":{"has_credits":false,"unlimited":false,"balance":null}}}}` + "\n"
	write(t, filepath.Join(dir, "sessions", "2026", "12", "11", "rollout-a.jsonl"),
		codexEvent("2026-12-11T07:01:00Z", 120, 100, 120, 100, 80, 20)+noCredits)
	s := newCodexSource(dir)
	s.scan(now)
	if q := s.quota(now); q.Plan != "pro" || len(q.Windows) != 2 {
		t.Fatalf("an empty snapshot replaced the earlier one: %+v", q)
	}
}

func TestCodexThreadIDFromFileName(t *testing.T) {
	id := "0199aaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	dir := t.TempDir()
	// No session_meta header: the thread id comes from the file name.
	write(t, filepath.Join(dir, "sessions", "2026", "12", "11", "rollout-2026-12-11T07-58-00-"+id+".jsonl"),
		codexEvent("2026-12-11T07:59:00Z", 120, 100, 120, 100, 80, 20))
	aoeDir := t.TempDir()
	write(t, filepath.Join(aoeDir, "profiles", "main", "sessions.json"), `[{"id": "aoe9", "title": "codex work", "acp_session_id": "`+id+`"}]`)
	s := newCodexSource(dir)
	s.scan(now)
	act := summarizeActive(now, s.recent(now), readAOESessions(filepath.Join(aoeDir, "config.toml")), Watch{})
	if len(act.Sessions) != 1 || act.Sessions[0].ID != "aoe9" {
		t.Fatalf("sessions = %+v", act.Sessions)
	}
}

func TestDiscoverAccountsSharedAndBlankDirs(t *testing.T) {
	home := t.TempDir()
	noBins(t)
	t.Setenv("CODEX_HOME", "")
	if err := os.MkdirAll(filepath.Join(home, "shared"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(home, "config.toml")
	write(t, cfg, `[session.agent_detect_as]
cw = "claude"
xw = "codex"
blank = "claude"
[session.agent_config_dir]
cw = "~/shared"
xw = "~/shared"
blank = ""
`)
	var got []string
	for _, s := range specsOf(t, home, cfg) {
		got = append(got, s.id+":"+s.agent)
	}
	// One directory may hold a Claude Code and a Codex login; a blank entry is no directory.
	if strings.Join(got, ",") != "cw:claude,xw:codex" {
		t.Fatalf("accounts = %v", got)
	}
}

func TestUnreadableConfigKeepsAccounts(t *testing.T) {
	home := t.TempDir()
	noBins(t)
	t.Setenv("CODEX_HOME", "")
	write(t, filepath.Join(home, ".claude-work", ".credentials.json"), `{"claudeAiOauth":{"subscriptionType":"pro"}}`)
	cfg := filepath.Join(home, "aoe", "config.toml")
	write(t, cfg, "[session.agent_detect_as]\nclaude-work = \"claude\"\n[session.agent_config_dir]\nclaude-work = \"~/.claude-work\"\n")
	s := New(Options{Home: home, AOEConfig: cfg, Now: func() time.Time { return now }, Logger: quiet()})
	if len(s.Report().Accounts) != 1 {
		t.Fatalf("accounts = %+v", s.Report().Accounts)
	}
	// The config cannot be read (here: a directory took its place).
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := discoverAccounts(home, cfg); err == nil {
		t.Fatal("no error for an unreadable config")
	}
	s.scan()
	if acc := s.Report().Accounts; len(acc) != 1 || acc[0].ID != "claude-work" {
		t.Fatalf("accounts after a failed read: %+v", acc)
	}
}

func TestNewLoginInSameDirResetsQuota(t *testing.T) {
	home := t.TempDir()
	noBins(t)
	t.Setenv("CODEX_HOME", "")
	dir := filepath.Join(home, ".claude-work")
	login := func(account, extra string) {
		write(t, filepath.Join(dir, ".claude.json"), `{"oauthAccount":{"accountUuid":"`+account+`","organizationUuid":"o1"}`+extra+`}`)
	}
	login("u1", "")
	cfg := filepath.Join(home, "aoe", "config.toml")
	write(t, cfg, "[session.agent_detect_as]\nclaude-work = \"claude\"\n[session.agent_config_dir]\nclaude-work = \"~/.claude-work\"\n")
	s := New(Options{Home: home, AOEConfig: cfg, QuotaEvery: time.Minute, Now: func() time.Time { return now }, Logger: quiet()})
	a := s.accounts[0]
	pct := 42.0
	release := make(chan struct{})
	a.fetch = func(context.Context) *Quota {
		<-release
		return &Quota{Source: "x", FetchedAt: now, Windows: []Window{{Name: "week", UsedPercent: &pct}}}
	}
	fetch := func() {
		s.startQuotas(context.Background())
		release <- struct{}{}
		waitIdle(s, a)
	}
	fetch()
	if q := s.Report().Accounts[0].Quota; len(q.Windows) != 1 {
		t.Fatalf("quota = %+v", q)
	}

	login("u1", `,"numStartups":7`) // the same login, its file rewritten
	s.scan()
	if q := s.Report().Accounts[0].Quota; len(q.Windows) != 1 {
		t.Fatalf("a rewrite of the same login dropped its quota: %+v", q)
	}

	login("u22", "") // another login (ids of different lengths: the file stamp sees a change even within one clock tick)
	s.scan()
	if q := s.Report().Accounts[0].Quota; q.Source != "pending" {
		t.Fatalf("the old login's quota is still shown: %+v", q)
	}

	// A fetch started for one login and finished after the next login is dropped.
	s.startQuotas(context.Background())
	login("u333", "")
	s.scan()
	release <- struct{}{}
	waitIdle(s, a)
	if q := s.Report().Accounts[0].Quota; q.Source != "pending" {
		t.Fatalf("a fetch for a replaced login was kept: %+v", q)
	}
}

func waitIdle(s *Service, a *account) {
	for {
		s.mu.RLock()
		busy := a.fetching
		s.mu.RUnlock()
		if !busy {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
