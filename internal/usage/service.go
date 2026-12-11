package usage

import (
	"context"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

// Options configures a Service.
type Options struct {
	Home       string        // the user's home directory
	AOEConfig  string        // aoe's config.toml, for per-tool account dirs
	ScanEvery  time.Duration // how often local logs are read
	QuotaEvery time.Duration // how often quota CLIs are run per account
	Logger     *slog.Logger
	Now        func() time.Time
}

// Service keeps the latest usage report and refreshes it in the background.
type Service struct {
	opt      Options
	accounts []*account

	mu     sync.RWMutex
	report Report
}

type usageSource interface {
	scan(now time.Time)
	usage(now time.Time) *Usage
}

type account struct {
	info  Account
	src   usageSource                      // local logs, read by the scan loop only
	codex *codexSource                     // Codex: quota comes from its logs
	fetch func(ctx context.Context) *Quota // quota from a CLI, if the agent has one
	note  string                           // shown when there is no quota source

	// Guarded by Service.mu.
	usage     *Usage
	quota     *Quota
	nextQuota time.Time
	fetching  bool
}

// New discovers the agent accounts on this machine.
func New(opt Options) *Service {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Logger == nil {
		opt.Logger = slog.Default()
	}
	s := &Service{opt: opt}
	for _, spec := range discoverAccounts(opt.Home, opt.AOEConfig) {
		s.accounts = append(s.accounts, s.newAccount(spec))
	}
	s.report = Report{GeneratedAt: opt.Now(), Accounts: []Account{}}
	return s
}

func (s *Service) newAccount(spec accountSpec) *account {
	a := &account{info: Account{ID: spec.id, Agent: spec.agent, Tool: spec.tool}}
	now := s.opt.Now
	switch spec.agent {
	case "claude":
		info := readClaudeAccount(spec.dir, spec.isDefault)
		a.info.Label = "Claude"
		if p := planLabel(info.Plan, info.Tier); p != "" {
			a.info.Label += " · " + p
		}
		a.info.Detail = info.Org
		if !spec.isDefault {
			a.info.Detail = joinNonEmpty(spec.tool, info.Org)
		}
		a.src = newClaudeSource(spec.dir)
		if bin, err := lookPath("claude", s.opt.Home); err == nil {
			dir, def := spec.dir, spec.isDefault
			a.fetch = func(ctx context.Context) *Quota { return fetchClaudeQuota(ctx, bin, dir, def, now) }
		} else {
			a.note = "claude CLI not found"
		}
	case "codex":
		a.info.Label = "Codex"
		if !spec.isDefault {
			a.info.Detail = spec.tool
		}
		a.codex = newCodexSource(spec.dir)
		a.src = a.codex
	case "kiro":
		a.info.Label = "Kiro"
		a.src = newKiroSource(spec.dir)
		a.note = "Kiro keeps no record of the credit allowance on this machine"
	case "antigravity":
		a.info.Label = "Antigravity"
		if bin, err := lookPath("agy", s.opt.Home); err == nil {
			a.fetch = func(ctx context.Context) *Quota { return fetchAntigravityQuota(ctx, bin, now) }
		}
	}
	return a
}

// Run refreshes the report until ctx ends.
func (s *Service) Run(ctx context.Context) {
	s.scan()
	scanT := time.NewTicker(s.opt.ScanEvery)
	quotaT := time.NewTicker(10 * time.Second)
	defer scanT.Stop()
	defer quotaT.Stop()
	s.startQuotas(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-scanT.C:
			s.scan()
		case <-quotaT.C:
			s.startQuotas(ctx)
		}
	}
}

// scan reads new log lines for every account and rebuilds the report.
func (s *Service) scan() {
	start := s.opt.Now()
	type result struct {
		u *Usage
		q *Quota
	}
	results := make([]result, len(s.accounts))
	for i, a := range s.accounts {
		if a.src == nil {
			continue
		}
		now := s.opt.Now()
		a.src.scan(now)
		results[i].u = a.src.usage(now)
		if a.codex != nil {
			results[i].q = a.codex.quota(now)
		}
	}
	s.mu.Lock()
	for i, a := range s.accounts {
		if results[i].u != nil {
			a.usage = results[i].u
		}
		if results[i].q != nil {
			a.quota = results[i].q
		}
	}
	s.rebuildLocked()
	s.mu.Unlock()
	s.opt.Logger.Debug("scan done", "took", s.opt.Now().Sub(start))
}

// startQuotas runs the quota CLIs that are due, each in its own goroutine.
func (s *Service) startQuotas(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opt.Now()
	for _, a := range s.accounts {
		if a.fetch == nil || a.fetching || now.Before(a.nextQuota) {
			continue
		}
		a.fetching = true
		go func(a *account) {
			cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			q := a.fetch(cctx)
			cancel()
			if q.Error != "" {
				s.opt.Logger.Warn("quota fetch failed", "account", a.info.ID, "error", q.Error)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			a.fetching = false
			next := s.opt.QuotaEvery
			if q.Error != "" {
				next = min(next, 5*time.Minute)
				if a.quota != nil && a.quota.Error == "" {
					// Keep the last good numbers, with the error alongside.
					kept := *a.quota
					kept.Error = q.Error
					q = &kept
				}
			}
			a.quota = q
			a.nextQuota = s.opt.Now().Add(next)
			s.rebuildLocked()
		}(a)
	}
}

// Refresh asks for new quota numbers now, unless they are under a minute old.
func (s *Service) Refresh() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opt.Now()
	var ids []string
	for _, a := range s.accounts {
		if a.fetch == nil || a.fetching || (a.quota != nil && now.Sub(a.quota.FetchedAt) < time.Minute) {
			continue
		}
		a.nextQuota = now
		ids = append(ids, a.info.ID)
	}
	return ids
}

func (s *Service) rebuildLocked() {
	r := Report{GeneratedAt: s.opt.Now(), Accounts: make([]Account, 0, len(s.accounts))}
	for _, a := range s.accounts {
		acc := a.info
		acc.Usage, acc.Quota = a.usage, a.quota
		switch {
		case acc.Quota == nil && a.fetch != nil:
			acc.Quota = &Quota{Source: "pending", Note: "Checking limits…"}
		case acc.Quota == nil && a.note != "":
			acc.Quota = &Quota{Note: a.note}
		}
		if acc.Quota != nil && acc.Quota.Plan != "" && a.info.Agent == "codex" {
			acc.Label = "Codex · " + titleCase(acc.Quota.Plan)
		}
		r.Accounts = append(r.Accounts, acc)
	}
	s.report = r
}

// Report returns the latest report.
func (s *Service) Report() Report {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.report
}

// Name is the module name on the desktop platform.
func (s *Service) Name() string { return "usage" }

// Register adds the usage calls: GET /desk-api/usage returns every registered agent
// account's usage and quota; POST /desk-api/usage/refresh asks for fresh quota numbers.
func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+platform.Prefix+"usage", func(w http.ResponseWriter, r *http.Request) {
		platform.WriteJSON(w, http.StatusOK, s.Report())
	})
	mux.HandleFunc("POST "+platform.Prefix+"usage/refresh", func(w http.ResponseWriter, r *http.Request) {
		platform.WriteJSON(w, http.StatusAccepted, map[string]any{"refreshing": nonNil(s.Refresh())})
	})
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func joinNonEmpty(parts ...string) string {
	out := ""
	for _, p := range parts {
		if p == "" {
			continue
		}
		if out != "" {
			out += " · "
		}
		out += p
	}
	return out
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// DefaultAOEConfig is where aoe keeps its config for the given home directory.
func DefaultAOEConfig(home string) string {
	return filepath.Join(home, ".config", "agent-of-empires", "config.toml")
}
