// Package usage collects token, credit and quota usage from the coding agents that aoe
// runs on this machine, one entry per agent account.
package usage

import "time"

// Report is the payload of GET /desk-api/usage.
type Report struct {
	GeneratedAt time.Time `json:"generated_at"`
	Watch       Watch     `json:"watch"`    // the models and efforts flagged when used
	Schedule    Schedule  `json:"schedule"` // how often the numbers are refreshed
	Accounts    []Account `json:"accounts"`
}

// Account is one login of one agent, e.g. the `claude-company` Claude Code account.
type Account struct {
	ID      string         `json:"id"`     // unique, e.g. "claude-company"
	Agent   string         `json:"agent"`  // claude, codex, kiro, antigravity, bedrock
	Tool    string         `json:"tool"`   // aoe tool name
	Label   string         `json:"label"`  // display name, e.g. "Claude · Team"
	Detail  string         `json:"detail"` // organization or account hint
	Quota   *Quota         `json:"quota,omitempty"`
	Usage   *Usage         `json:"usage,omitempty"`
	Active  *Active        `json:"active,omitempty"` // absent when the agent keeps no local log
	Bedrock *BedrockStatus `json:"bedrock,omitempty"`
}

// Active lists the sessions that used an account recently.
type Active struct {
	Window   string          `json:"window"`   // e.g. "15m"
	Sessions []ActiveSession `json:"sessions"` // most recently active first
}

// ActiveSession is one session's use of an account within the Active window. Sessions
// aoe runs carry its id, title and group; any other run (a script, a review CLI) is
// named after its working directory, with Via saying what started it.
type ActiveSession struct {
	ID      string    `json:"id,omitempty"` // aoe session id
	Name    string    `json:"name"`
	Group   string    `json:"group,omitempty"`
	Via     string    `json:"via,omitempty"` // set outside aoe, e.g. "codex exec review"
	Last    time.Time `json:"last"`
	Models  []string  `json:"models,omitempty"`  // models it used in the window
	Efforts []string  `json:"efforts,omitempty"` // effort levels it used in the window
	Watched []string  `json:"watched,omitempty"` // which of those are on the watch list
	Totals
}

// Watch lists the models and effort levels to use only on demand; a session using one is
// flagged. Models are glob patterns over the model id, matched case-insensitively with "."
// and "-" treated alike ("*fable-5*" matches claude-fable-5-2); efforts match exactly.
type Watch struct {
	Models  []string `json:"models"`
	Efforts []string `json:"efforts"`
}

// Schedule says how often the server re-reads logs and asks the CLIs for plan limits.
type Schedule struct {
	LogsSeconds   int `json:"logs_seconds"`
	LimitsSeconds int `json:"limits_seconds"`
}

// Quota is the provider's view of the plan limits, as last fetched.
type Quota struct {
	Source    string    `json:"source"`
	FetchedAt time.Time `json:"fetched_at"`
	// AsOf is when the provider produced the numbers, when that differs from FetchedAt
	// (Codex only records them when it is used).
	AsOf    *time.Time `json:"as_of,omitempty"`
	Profile string     `json:"profile,omitempty"` // isolated AWS CLI profile, when present
	Region  string     `json:"region,omitempty"`
	Billing string     `json:"billing,omitempty"` // api or subscription when identified
	Plan    string     `json:"plan,omitempty"`
	Credits string     `json:"credits,omitempty"`
	Windows []Window   `json:"windows,omitempty"`
	Note    string     `json:"note,omitempty"`
	Error   string     `json:"error,omitempty"`
}

// Window is one limit, such as a 5-hour or weekly allowance.
type Window struct {
	Name        string     `json:"name"`
	Headline    bool       `json:"headline,omitempty"` // the allowance the account is judged by: weekly, or Kiro's plan month
	UsedPercent *float64   `json:"used_percent,omitempty"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
	ResetsText  string     `json:"resets_text,omitempty"`
	Detail      string     `json:"detail,omitempty"`
}

// Usage is what this machine recorded locally for the account.
type Usage struct {
	Unit         string            `json:"unit"` // "tokens" or "credits"
	Windows      map[string]Totals `json:"windows"`
	Models7d     []ModelTotals     `json:"models_7d"` // every model used in 7 days, most recently used first
	Daily        []DayTotals       `json:"daily"`     // UTC days, oldest first
	Files        int               `json:"files"`
	LastActivity *time.Time        `json:"last_activity,omitempty"`
	Note         string            `json:"note,omitempty"`
}

// Totals sums usage over a period. Input excludes cached input.
type Totals struct {
	Input      int64   `json:"input"`
	Output     int64   `json:"output"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	Reasoning  int64   `json:"reasoning"`
	Requests   int64   `json:"requests"`
	Credits    float64 `json:"credits"`
}

// ModelTotals is Totals for one model, with the time of its latest record.
type ModelTotals struct {
	Model    string    `json:"model"`
	LastUsed time.Time `json:"last_used"`
	Totals
}

// DayTotals is Totals for one UTC day.
type DayTotals struct {
	Day    string            `json:"day"`
	Models map[string]Totals `json:"models,omitempty"` // token breakdown for the daily heatmap
	Totals
}

func (t *Totals) add(o Totals) {
	t.Input += o.Input
	t.Output += o.Output
	t.CacheRead += o.CacheRead
	t.CacheWrite += o.CacheWrite
	t.Reasoning += o.Reasoning
	t.Requests += o.Requests
	t.Credits += o.Credits
}
