package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// fetchKiroQuota runs Kiro's own /usage command, `kiro-cli chat --no-interactive /usage`,
// which asks Kiro's service for the plan's credits; the CLI answers it itself, no model is
// called. Kiro saves an empty chat session for every run, so the run's empty sessions are
// deleted again through kiro-cli. The run has a private directory of its own, and only
// sessions Kiro lists for that directory are touched.
func fetchKiroQuota(ctx context.Context, bin string, now func() time.Time, log *slog.Logger) *Quota {
	q := &Quota{Source: "kiro-cli /usage", FetchedAt: now()}
	err := inTempDir(func(dir string) error {
		out, err := runIn(ctx, dir, bin, []string{"chat", "--no-interactive", "/usage"})
		// Tidy up even when the usage run failed or timed out: it may have saved a session.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if n, cerr := deleteKiroRunSessions(cctx, dir, bin); cerr != nil {
			log.Warn("kiro: could not delete the empty session of a usage run", "error", cerr)
		} else {
			log.Debug("kiro: deleted the usage run's empty sessions", "count", n)
		}
		if perr := parseKiroUsage(stripANSI(string(out)), q); perr != nil {
			q.Error = errText(err, perr)
		}
		return nil
	})
	if err != nil {
		q.Error = err.Error()
	}
	return q
}

var (
	ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	// "Estimated Usage | resets on 2027-01-01 | KIRO POWER"
	kiroHeaderRe = regexp.MustCompile(`(?i)^estimated usage\s*\|\s*resets on (\d{4}-\d{2}-\d{2})\s*(?:\|\s*(.*?))?\s*$`)
	// "Credits (1005.89 of 10000 covered in plan), 10.1%"
	kiroCreditsRe = regexp.MustCompile(`^(.+?)\s*\(\s*([\d.,]+)\s+of\s+([\d.,]+)[^)]*\)`)
	// "Overages: Disabled"
	kiroOveragesRe = regexp.MustCompile(`(?i)^overages:\s*(.+?)\s*$`)
)

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

// parseKiroUsage reads the plan, its reset date and each credit allowance from Kiro's
// /usage output. The plan's own credits are the "month" window, the account's headline, and
// the reset date is theirs; any other allowance (bonus credits) is a window of its own,
// without a reset date, since it keeps its own expiry.
func parseKiroUsage(text string, q *Quota) error {
	var resets *time.Time
	var resetText, overages string
	type allowance struct {
		label       string
		used, limit float64
	}
	var found []allowance
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if m := kiroHeaderRe.FindStringSubmatch(line); m != nil {
			if t, err := time.Parse("2006-01-02", m[1]); err == nil {
				resets, resetText = &t, m[1]
			}
			q.Plan = m[2]
			continue
		}
		if m := kiroOveragesRe.FindStringSubmatch(line); m != nil {
			overages = strings.ToLower(m[1])
			continue
		}
		if m := kiroCreditsRe.FindStringSubmatch(line); m != nil {
			used, uerr := strconv.ParseFloat(strings.ReplaceAll(m[2], ",", ""), 64)
			limit, lerr := strconv.ParseFloat(strings.ReplaceAll(m[3], ",", ""), 64)
			if uerr == nil && lerr == nil && limit > 0 {
				found = append(found, allowance{m[1], used, limit})
			}
		}
	}
	if len(found) == 0 {
		return fmt.Errorf("no credit allowance in kiro-cli output: %q", firstLine(text))
	}
	for _, a := range found {
		pct := a.used / a.limit * 100
		w := Window{Name: strings.ToLower(a.label), UsedPercent: &pct,
			Detail: trimNum(a.used) + " of " + trimNum(a.limit) + " credits"}
		if strings.EqualFold(a.label, "credits") {
			w.Name, w.Headline, w.ResetsAt, w.ResetsText = "month", true, resets, resetText
			q.Credits = trimNum(max(0, a.limit-a.used))
			if overages != "" {
				w.Detail += " · overages " + overages
			}
		}
		q.Windows = append(q.Windows, w)
	}
	return nil
}

// trimNum formats a credit amount with at most two decimals: 8994.11, 10000.
func trimNum(f float64) string { return trimDecimal(strconv.FormatFloat(f, 'f', 2, 64)) }

// kiroPlanName turns Kiro's plan ("KIRO POWER") into a label part ("Power").
func kiroPlanName(plan string) string {
	words := strings.Fields(plan)
	if len(words) > 1 && strings.EqualFold(words[0], "kiro") {
		words = words[1:]
	}
	for i, w := range words {
		words[i] = titleCase(strings.ToLower(w))
	}
	return strings.Join(words, " ")
}

// deleteKiroRunSessions deletes the sessions Kiro saved for a usage run: those it lists for
// the run's private directory, and only while they hold no messages.
func deleteKiroRunSessions(ctx context.Context, dir, bin string) (int, error) {
	out, err := runIn(ctx, dir, bin, []string{"chat", "--list-sessions", "--format", "json"})
	if err != nil {
		return 0, fmt.Errorf("list sessions: %s", errText(err, nil))
	}
	var listed []struct {
		CWD      string `json:"cwd"`
		Sessions []struct {
			SessionID    string `json:"sessionId"`
			MessageCount *int   `json:"messageCount"` // nil when Kiro does not say
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &listed); err != nil {
		return 0, fmt.Errorf("list sessions: %w", err)
	}
	ours := map[string]bool{dir: true}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		ours[real] = true
	}
	n := 0
	for _, l := range listed {
		if !ours[l.CWD] {
			continue
		}
		for _, s := range l.Sessions {
			if s.SessionID == "" || s.MessageCount == nil || *s.MessageCount != 0 {
				continue // never a session that holds, or may hold, a conversation
			}
			if _, err := runIn(ctx, dir, bin, []string{"chat", "--delete-session", s.SessionID}); err != nil {
				return n, fmt.Errorf("delete session %s: %s", s.SessionID, errText(err, nil))
			}
			n++
		}
	}
	return n, nil
}
