package usage

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const kiroUsageOut = "\x1b[1mEstimated Usage | resets on 2027-01-01 | KIRO POWER\x1b[0m\n" +
	"Credits (1005.89 of 10000 covered in plan), 10.1%\n" +
	"Overages: Disabled\n" +
	"Your plan is managed by your organization's administrator.\n"

func TestParseKiroUsage(t *testing.T) {
	q := &Quota{}
	if err := parseKiroUsage(stripANSI(kiroUsageOut+"Bonus credits (50 of 200 expire Feb 1), 25%\n"), q); err != nil {
		t.Fatal(err)
	}
	if q.Plan != "KIRO POWER" || kiroPlanName(q.Plan) != "Power" || q.Credits != "8994.11" || len(q.Windows) != 2 {
		t.Fatalf("quota = %+v", q)
	}
	m := q.Windows[0]
	if m.Name != "month" || !m.Headline || *m.UsedPercent < 10.05 || *m.UsedPercent > 10.06 ||
		m.ResetsAt == nil || m.ResetsAt.Format(time.RFC3339) != "2027-01-01T00:00:00Z" ||
		m.Detail != "1005.89 of 10000 credits · overages disabled" {
		t.Errorf("month = %+v", m)
	}
	// Bonus credits keep their own expiry: the plan's reset date is not theirs.
	if b := q.Windows[1]; b.Name != "bonus credits" || b.Headline || *b.UsedPercent != 25 || b.Detail != "50 of 200 credits" ||
		b.ResetsAt != nil || b.ResetsText != "" {
		t.Errorf("bonus = %+v", b)
	}
	if err := parseKiroUsage("You are not logged in, please log in with kiro-cli login", &Quota{}); err == nil {
		t.Error("no error for output without credits")
	}
}

// fakeKiro writes a kiro-cli stand-in: /usage prints usageOut; --list-sessions lists, for the
// run's directory, an empty session, a busy one and two whose message count is missing or
// null, plus an empty one elsewhere; --delete-session records the id in $HOME/deleted.
func fakeKiro(t *testing.T, usageOut string) (bin, home string) {
	t.Helper()
	dir := t.TempDir()
	home = filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	bin = filepath.Join(dir, "kiro-cli")
	script := `#!/bin/sh
case "$*" in
  "chat --no-interactive /usage") cat "$HOME/usage.txt" ;;
  "chat --list-sessions --format json")
    printf '[{"cwd":"%s","sessions":[{"sessionId":"empty-1","messageCount":0},{"sessionId":"busy-1","messageCount":3},{"sessionId":"unknown-1"},{"sessionId":"null-1","messageCount":null}]},' "$(pwd -P)"
    printf '{"cwd":"/elsewhere","sessions":[{"sessionId":"other-1","messageCount":0}]}]' ;;
  "chat --delete-session "*) echo "$3" >> "$HOME/deleted" ;;
  *) echo "unexpected: $*" >&2; exit 2 ;;
esac
`
	write(t, filepath.Join(home, "usage.txt"), usageOut)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, home
}

func TestFetchKiroQuotaDeletesOnlyItsEmptySession(t *testing.T) {
	bin, home := fakeKiro(t, kiroUsageOut)
	q := fetchKiroQuota(context.Background(), bin, func() time.Time { return now }, quiet())
	if q.Error != "" || q.Source != "kiro-cli /usage" || len(q.Windows) != 1 || q.Credits != "8994.11" {
		t.Fatalf("quota = %+v", q)
	}
	b, err := os.ReadFile(filepath.Join(home, "deleted"))
	if err != nil || string(b) != "empty-1\n" {
		t.Fatalf("deleted = %q, %v", b, err)
	}
}

func TestFetchKiroQuotaTidiesUpAfterUnreadableOutput(t *testing.T) {
	bin, home := fakeKiro(t, "something new\n")
	q := fetchKiroQuota(context.Background(), bin, func() time.Time { return now }, quiet())
	if !strings.Contains(q.Error, "no credit allowance") || len(q.Windows) != 0 {
		t.Fatalf("quota = %+v", q)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "deleted")); string(b) != "empty-1\n" {
		t.Fatalf("deleted = %q", b)
	}
}

func TestKiroLabelFromPlan(t *testing.T) {
	pct := 10.0
	s := &Service{opt: Options{Now: func() time.Time { return now }}}
	s.accounts = []*account{{spec: accountSpec{id: "kiro", agent: "kiro"}, info: Account{ID: "kiro", Label: "Kiro"},
		quota: &Quota{Plan: "KIRO POWER", Windows: []Window{{Name: "month", UsedPercent: &pct}}}}}
	s.rebuildLocked()
	if l := s.Report().Accounts[0].Label; l != "Kiro · Power" {
		t.Fatalf("label = %q", l)
	}
}
