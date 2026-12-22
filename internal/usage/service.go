package usage

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

// Options configures a Service.
type Options struct {
	Home       string        // the user's home directory
	AOEConfig  string        // aoe's config.toml, for per-tool account dirs and its sessions
	ScanEvery  time.Duration // how often local logs are read
	QuotaEvery time.Duration // how often quota CLIs are run per account
	Watch      Watch         // models and efforts to flag when a session uses them
	Logger     *slog.Logger
	Now        func() time.Time
}

// Service keeps the latest usage report and refreshes it in the background.
//
// The scan loop (Run) owns the log sources and is the only writer of the accounts list;
// everything the HTTP handlers and the quota goroutines touch is guarded by mu.
type Service struct {
	opt Options
	aoe aoeIndex // read by the scan loop only

	mu       sync.RWMutex
	accounts []*account
	report   Report
	bedrock  *Account // optional catalog check, independent of AoE sessions

	fetches sync.WaitGroup // quota runs in flight
}

type usageSource interface {
	scan(now time.Time)
	usage(now time.Time) *Usage
	recent(now time.Time) []recentEvent
}

type account struct {
	spec  accountSpec
	src   usageSource                      // local logs, read by the scan loop only
	codex *codexSource                     // Codex: quota comes from its logs
	fetch func(ctx context.Context) *Quota // quota from a CLI, if the agent has one
	note  string                           // shown when there is no quota source
	meta  string                           // Claude: stamps of the login files last read
	login string                           // Claude: which login the directory holds

	// Guarded by Service.mu.
	info      Account
	usage     *Usage
	active    *Active
	quota     *Quota // the last good quota
	quotaErr  string // why the latest attempt failed, if it did
	nextQuota time.Time
	fetching  bool
	gen       int // bumped when the login changes; a fetch for an older login is dropped
}

// New discovers the agent accounts on this machine and publishes them, with their limits
// pending, before the first scan.
func New(opt Options) *Service {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Logger == nil {
		opt.Logger = slog.Default()
	}
	s := &Service{opt: opt, bedrock: bedrockCatalog(opt.Home)}
	specs, err := discoverAccounts(opt.Home, opt.AOEConfig)
	if err != nil {
		opt.Logger.Warn("aoe config unreadable; only default logins for now", "error", err)
	}
	for _, spec := range specs {
		a := s.newAccount(spec)
		s.refreshMeta(a)
		s.accounts = append(s.accounts, a)
	}
	s.rebuildLocked()
	return s
}

func (s *Service) newAccount(spec accountSpec) *account {
	a := &account{spec: spec, info: Account{ID: spec.id, Agent: spec.agent, Tool: spec.tool}}
	now := s.opt.Now
	switch spec.agent {
	case "claude":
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
		// Keep API cards in their column even during the first log scan.
		if q := a.codex.quota(now()); q.Billing == "api" {
			a.quota = q
		}
	case "kiro":
		a.info.Label = "Kiro"
		a.src = newKiroSource(spec.dir)
		if bin, err := lookPath("kiro-cli", s.opt.Home); err == nil {
			log := s.opt.Logger
			a.fetch = func(ctx context.Context) *Quota { return fetchKiroQuota(ctx, bin, now, log) }
		} else {
			a.note = "kiro-cli not found"
		}
	case "antigravity":
		a.info.Label = "Antigravity"
		if bin, err := lookPath("agy", s.opt.Home); err == nil {
			a.fetch = func(ctx context.Context) *Quota { return fetchAntigravityQuota(ctx, bin, now) }
		}
	}
	return a
}

// refreshMeta re-reads a Claude account's plan and organization when its login files
// changed, so a new login in the same directory shows under its own name.
func (s *Service) refreshMeta(a *account) {
	if a.spec.agent != "claude" {
		return
	}
	cfg := claudeConfigFile(a.spec.dir, a.spec.isDefault)
	meta := fileStamp(filepath.Join(a.spec.dir, ".credentials.json")) + "|" + fileStamp(cfg)
	if meta == a.meta {
		return
	}
	a.meta = meta
	info := readClaudeAccount(a.spec.dir, a.spec.isDefault)
	label := "Claude"
	if p := planLabel(info.Plan, info.Tier); p != "" {
		label += " · " + p
	}
	detail := info.Org
	if !a.spec.isDefault {
		detail = joinNonEmpty(a.spec.tool, info.Org)
	}
	s.mu.Lock()
	a.info.Label, a.info.Detail = label, detail
	if a.login != "" && info.Login != "" && info.Login != a.login {
		// Another login in the same directory: the old login's limits no longer apply.
		a.quota, a.quotaErr, a.nextQuota = nil, "", time.Time{}
		a.gen++
	}
	if info.Login != "" {
		a.login = info.Login
	}
	s.mu.Unlock()
}

// fileStamp identifies a file's current content by its modification time and size.
func fileStamp(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return strconv.FormatInt(st.ModTime().UnixNano(), 10) + "/" + strconv.FormatInt(st.Size(), 10)
}

// Run refreshes the report until ctx ends, then waits for the quota runs still in flight:
// a run tidies up after its CLI even when ctx ends (see fetchKiroQuota).
func (s *Service) Run(ctx context.Context) {
	defer s.fetches.Wait()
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

// reconcile follows aoe's registered accounts: new ones are added, removed ones dropped,
// and unchanged ones keep what their sources have read.
func (s *Service) reconcile() {
	specs, err := discoverAccounts(s.opt.Home, s.opt.AOEConfig)
	if err != nil {
		// A failed read is not a config without registrations: keep the accounts as they are.
		s.opt.Logger.Warn("aoe config unreadable; accounts unchanged", "error", err)
		for _, a := range s.accounts {
			s.refreshMeta(a)
		}
		return
	}
	old := map[string]*account{}
	for _, a := range s.accounts {
		old[a.spec.id] = a
	}
	next := make([]*account, 0, len(specs))
	changed := len(specs) != len(s.accounts)
	for i, spec := range specs {
		a := old[spec.id]
		if a == nil || a.spec != spec {
			a, changed = s.newAccount(spec), true
		} else if i >= len(s.accounts) || s.accounts[i] != a {
			changed = true
		}
		s.refreshMeta(a)
		next = append(next, a)
	}
	if changed {
		s.mu.Lock()
		s.accounts = next
		s.mu.Unlock()
		s.opt.Logger.Info("accounts changed", "count", len(next))
	}
}

// scan reads new log lines for every account and rebuilds the report.
func (s *Service) scan() {
	start := s.opt.Now()
	s.reconcile()
	bedrock := bedrockCatalog(s.opt.Home)
	sessions := s.aoe.read(s.opt.AOEConfig)
	type result struct {
		u   *Usage
		act *Active
		q   *Quota
	}
	results := make([]result, len(s.accounts))
	for i, a := range s.accounts {
		if a.src == nil {
			continue
		}
		now := s.opt.Now()
		a.src.scan(now)
		results[i].u = a.src.usage(now)
		results[i].act = summarizeActive(now, a.src.recent(now), sessions, s.opt.Watch)
		if a.codex != nil {
			results[i].q = a.codex.quota(now)
		}
	}
	s.mu.Lock()
	s.bedrock = bedrock
	for i, a := range s.accounts {
		r := results[i]
		if r.u != nil {
			a.usage, a.active = r.u, r.act
		}
		if r.q != nil {
			a.quota, a.quotaErr = r.q, ""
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
		gen := a.gen
		s.fetches.Add(1)
		go func(a *account) {
			defer s.fetches.Done()
			cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			q := a.fetch(cctx)
			cancel()
			if q.Error != "" {
				s.opt.Logger.Warn("quota fetch failed", "account", a.spec.id, "error", q.Error)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			a.fetching = false
			if a.gen != gen {
				return // fetched for a login that has since been replaced
			}
			next := s.opt.QuotaEvery
			if q.Error != "" {
				// Keep the last good numbers, however many attempts fail, with the latest error
				// beside them; with none, show the latest failed attempt itself.
				next = min(next, 5*time.Minute)
				a.quotaErr = q.Error
				if a.quota == nil || a.quota.Error != "" {
					a.quota = q
				}
			} else {
				a.quota, a.quotaErr = q, ""
			}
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
		if a.fetch == nil || a.fetching || (a.quota != nil && a.quotaErr == "" && now.Sub(a.quota.FetchedAt) < time.Minute) {
			continue
		}
		a.nextQuota = now
		ids = append(ids, a.info.ID)
	}
	return ids
}

func (s *Service) rebuildLocked() {
	r := Report{
		GeneratedAt: s.opt.Now(),
		Watch:       Watch{Models: nonNil(s.opt.Watch.Models), Efforts: nonNil(s.opt.Watch.Efforts)},
		Schedule:    Schedule{LogsSeconds: int(s.opt.ScanEvery.Seconds()), LimitsSeconds: int(s.opt.QuotaEvery.Seconds())},
		Accounts:    make([]Account, 0, len(s.accounts)),
	}
	for _, a := range s.accounts {
		acc := a.info
		acc.Usage, acc.Active = a.usage, a.active
		if a.quota != nil {
			q := *a.quota
			if a.quotaErr != "" {
				q.Error = a.quotaErr
			}
			acc.Quota = &q
		}
		switch {
		case acc.Quota == nil && a.fetch != nil:
			acc.Quota = &Quota{Source: "pending", Note: "Checking limits…"}
		case acc.Quota == nil && a.note != "":
			acc.Quota = &Quota{Note: a.note}
		}
		if q := acc.Quota; q != nil {
			switch {
			case a.spec.agent == "codex" && q.Billing == "api":
				acc.Label = "Codex · API"
				if strings.EqualFold(acc.Detail, "codex-api") {
					acc.Detail = ""
				}
			case a.spec.agent == "codex" && q.Billing == "subscription":
				acc.Label = "Codex · Subscription (" + titleCase(q.Plan) + ")"
			case a.spec.agent == "codex" && q.Plan != "":
				acc.Label = "Codex · " + titleCase(q.Plan)
			case a.spec.agent == "kiro" && q.Plan != "":
				acc.Label = "Kiro · " + kiroPlanName(q.Plan)
			}
		}
		r.Accounts = append(r.Accounts, acc)
	}
	if s.bedrock != nil {
		r.Accounts = append(r.Accounts, *s.bedrock)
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
	mux.HandleFunc("POST "+platform.Prefix+"usage/bedrock", s.refreshBedrock)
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
