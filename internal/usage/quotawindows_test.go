package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The quota windows each provider reports, in the current formats with made-up numbers.

const claudeNote = "You are currently using your subscription to power your Claude Code usage"

// claudeContributions stands in for the statistics Claude Code's /usage prints after the
// limits: a heading, then summary lines that also hold "·" and percentages.
const claudeContributions = "\nWhat's contributing to your usage?\n" +
	"Last 24h · 120 requests · 2 sessions\n" +
	"  40%  Example suggestion · example detail\n"

// claudeProgressUsage is /usage with the progress segments of the current format.
const claudeProgressUsage = claudeNote + "\n\n" +
	"Current session: 27% used · 2h 10m of 5h · resets Dec 11, 1:40pm (UTC)\n" +
	"Current week (all models): 58% used · day 3 of 7 · resets Dec 16, 9am (UTC)\n" +
	"Current week (Fable): 21% used · resets Dec 16, 9am (UTC)\n" +
	claudeContributions

var claudeProgressWindows = []wantWindow{
	{"session", false, 27, "Dec 11, 1:40pm (UTC)", "2026-12-11T13:40:00Z"},
	{"week (all models)", true, 58, "Dec 16, 9am (UTC)", "2026-12-16T09:00:00Z"},
	{"week (Fable)", true, 21, "Dec 16, 9am (UTC)", "2026-12-16T09:00:00Z"},
}

type wantWindow struct {
	name     string
	headline bool
	pct      float64
	text     string // resets_text
	reset    string // resets_at in RFC 3339, UTC
}

func showWindow(w Window) string {
	pct, reset := "nil", ""
	if w.UsedPercent != nil {
		pct = fmt.Sprint(*w.UsedPercent)
	}
	if w.ResetsAt != nil {
		reset = w.ResetsAt.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("{%q headline=%v %s%% text=%q reset=%q detail=%q}", w.Name, w.Headline, pct, w.ResetsText, reset, w.Detail)
}

func checkWindows(t *testing.T, got []Window, want []wantWindow) {
	t.Helper()
	if len(got) != len(want) {
		var s []string
		for _, w := range got {
			s = append(s, showWindow(w))
		}
		t.Fatalf("got %d windows, want %d: %v", len(got), len(want), s)
	}
	for i, w := range want {
		g := got[i]
		reset := ""
		if g.ResetsAt != nil {
			reset = g.ResetsAt.UTC().Format(time.RFC3339)
		}
		if g.Name != w.name || g.Headline != w.headline || g.UsedPercent == nil || *g.UsedPercent != w.pct ||
			g.ResetsText != w.text || reset != w.reset || g.Detail != "" {
			t.Errorf("window %d = %s, want %+v", i, showWindow(g), w)
		}
	}
}

func TestParseClaudeUsageCurrentFormat(t *testing.T) {
	for _, c := range []struct {
		name string
		text string
		want []wantWindow
	}{{
		name: "progress segments before the reset",
		text: claudeProgressUsage,
		want: claudeProgressWindows,
	}, {
		// No session in progress: /usage has no session line, and none is made up.
		name: "weekly limits only",
		text: claudeNote + "\n\n" +
			"Current week (all models): 92% used · day 6 of 7 · resets Dec 13, 4pm (UTC)\n" +
			"Current week (Fable): 66% used · resets Dec 13, 4pm (UTC)\n" + claudeContributions,
		want: []wantWindow{
			{"week (all models)", true, 92, "Dec 13, 4pm (UTC)", "2026-12-13T16:00:00Z"},
			{"week (Fable)", true, 66, "Dec 13, 4pm (UTC)", "2026-12-13T16:00:00Z"},
		},
	}, {
		name: "more model labels, zero, and segments in any order",
		text: claudeNote + "\n\n" +
			"Current session: 0% used · 0m of 5h\n" +
			"Current week (all models): 0% used · day 1 of 7 · resets Dec 18, 9:30am (UTC)\n" +
			"Current week (Opus 5.5): 12.5% used · day 4 of 7 · resets Dec 17, 11am (UTC)\n" +
			"Current week (Sonnet only): 100% used · resets Dec 17, 11:30am (UTC) · day 4 of 7\n" +
			"Current week (Fable): 7% used · day 4 of 7\n" + claudeContributions,
		want: []wantWindow{
			{"session", false, 0, "", ""},
			{"week (all models)", true, 0, "Dec 18, 9:30am (UTC)", "2026-12-18T09:30:00Z"},
			{"week (Opus 5.5)", true, 12.5, "Dec 17, 11am (UTC)", "2026-12-17T11:00:00Z"},
			{"week (Sonnet only)", true, 100, "Dec 17, 11:30am (UTC)", "2026-12-17T11:30:00Z"},
			{"week (Fable)", true, 7, "", ""},
		},
	}, {
		// The statistics are about this machine's sessions, never limits, even where a
		// line reads like one.
		name: "nothing from the statistics",
		text: claudeNote + "\n\nCurrent week (all models): 58% used · day 3 of 7 · resets Dec 16, 9am (UTC)\n" +
			"\nWhat’s contributing to your usage?\nCurrent week (Opus): 5% used\n" + claudeContributions,
		want: []wantWindow{
			{"week (all models)", true, 58, "Dec 16, 9am (UTC)", "2026-12-16T09:00:00Z"},
		},
	}} {
		t.Run(c.name, func(t *testing.T) {
			ws, note := parseClaudeUsage(c.text, now)
			if note != claudeNote {
				t.Errorf("note = %q", note)
			}
			checkWindows(t, ws, c.want)
		})
	}
}

func TestFetchClaudeQuotaCurrentFormat(t *testing.T) {
	dir := t.TempDir()
	out, err := json.Marshal(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": claudeProgressUsage})
	if err != nil {
		t.Fatal(err)
	}
	outFile, bin := filepath.Join(dir, "usage.json"), filepath.Join(dir, "claude")
	write(t, outFile, string(out))
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat '"+outFile+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	q := fetchClaudeQuota(context.Background(), bin, dir, true, func() time.Time { return now })
	if q.Error != "" || q.Note != claudeNote {
		t.Fatalf("quota = %+v", q)
	}
	checkWindows(t, q.Windows, claudeProgressWindows)
}

// Codex now reports its weekly limit as the primary window, with no secondary one.
func TestCodexQuotaWeeklyPrimaryOnly(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "sessions", "2026", "12", "11", "rollout-a.jsonl"),
		`{"timestamp":"2026-12-11T07:30:00Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"limit_id":"codex","limit_name":null,`+
			`"primary":{"used_percent":37.5,"window_minutes":10080,"resets_at":1797508800},"secondary":null,`+
			`"credits":{"has_credits":true,"unlimited":false,"balance":"1250.5000000000"},"individual_limit":null,"spend_control_reached":null,"plan_type":"plus","rate_limit_reached_type":null}}}`+"\n")
	s := newCodexSource(dir)
	s.scan(now)
	q := s.quota(now)
	if q.Error != "" || q.Plan != "plus" || q.Credits != "1250.5" {
		t.Fatalf("quota = %+v", q)
	}
	checkWindows(t, q.Windows, []wantWindow{{"week", true, 37.5, "", "2026-12-17T12:00:00Z"}})
}

// agy reports two groups of a weekly and a 5-hour bucket. A group past its weekly limit has
// its 5-hour bucket disabled, which still reports a remaining fraction of 1.
func TestAntigravityWindowsTwoGroups(t *testing.T) {
	raw := `{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[
		{"name":"Gemini Models","buckets":[
			{"id":"gemini-weekly","name":"Weekly Limit Remaining","description":"You have hit your weekly limit.","window":"weekly","remaining_fraction":0,"reset_time":"2026-12-13T06:00:00Z"},
			{"id":"gemini-5h","name":"Five Hour Limit Remaining","description":"The 5-hour limit does not apply while the weekly limit is reached.","window":"5h","disabled":true,"remaining_fraction":1}]},
		{"name":"Claude and GPT models","buckets":[
			{"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":1},
			{"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.75,"reset_time":"2026-12-11T10:00:00Z"}]}]}}}`
	var u agyUsage
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatal(err)
	}
	ws := antigravityWindows(u)
	if len(ws) != 4 {
		t.Fatalf("got %d windows: %+v", len(ws), ws)
	}
	if w := ws[0]; w.Name != "Gemini Models · week" || !w.Headline || w.UsedPercent == nil || *w.UsedPercent != 100 ||
		w.ResetsAt == nil || w.Detail != "You have hit your weekly limit." {
		t.Errorf("window 0 = %s", showWindow(w))
	}
	if w := ws[1]; w.Name != "Gemini Models · 5-hour" || w.Headline || w.UsedPercent != nil || w.ResetsAt != nil || w.Detail != "not in effect" {
		t.Errorf("window 1 = %s", showWindow(w))
	}
	checkWindows(t, ws[2:], []wantWindow{
		{"Claude and GPT models · week", true, 0, "", ""},
		{"Claude and GPT models · 5-hour", false, 25, "", "2026-12-11T10:00:00Z"},
	})
}
