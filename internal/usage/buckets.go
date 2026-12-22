package usage

import (
	"sort"
	"time"
)

// retention is how far back usage is kept and reported.
const retention = 30 * 24 * time.Hour

// buckets holds usage per UTC hour and model.
type buckets map[int64]map[string]*hourTotals

// hourTotals is one model's usage in one hour, with the time of its latest record there.
type hourTotals struct {
	Totals
	last time.Time
}

func (b buckets) add(at time.Time, model string, t Totals) {
	if model == "" {
		model = "unknown"
	}
	h := at.UTC().Truncate(time.Hour).Unix()
	m := b[h]
	if m == nil {
		m = map[string]*hourTotals{}
		b[h] = m
	}
	cur := m[model]
	if cur == nil {
		cur = &hourTotals{}
		m[model] = cur
	}
	cur.add(t)
	if at.After(cur.last) {
		cur.last = at
	}
}

// merge adds another set of buckets into b.
func (b buckets) merge(o buckets) {
	for h, m := range o {
		into := b[h]
		if into == nil {
			into = map[string]*hourTotals{}
			b[h] = into
		}
		for model, t := range m {
			cur := into[model]
			if cur == nil {
				cur = &hourTotals{}
				into[model] = cur
			}
			cur.add(t.Totals)
			if t.last.After(cur.last) {
				cur.last = t.last
			}
		}
	}
}

// prune drops hours before the retention start; the hour that straddles the 30-day
// cutoff is kept, as everywhere else (see retentionStart).
func (b buckets) prune(now time.Time) {
	cut := retentionStart(now).Unix()
	for h := range b {
		if h < cut {
			delete(b, h)
		}
	}
}

// summarize builds the reported usage from the hourly buckets of all sources.
func summarize(now time.Time, unit string, sources []buckets, last time.Time) *Usage {
	windows := map[string]time.Duration{"5h": 5 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": retention}
	u := &Usage{Unit: unit, Windows: map[string]Totals{}}
	models := map[string]*ModelTotals{}
	days := map[string]*DayTotals{}
	// The account's log files are merged first, so a model's hour is judged by its latest
	// record in the whole account, however the records are split between files.
	all := buckets{}
	for _, b := range sources {
		all.merge(b)
	}
	for h, m := range all {
		if time.Unix(h, 0).After(now) {
			continue // dated in the future (clock skew); the current hour still counts
		}
		hourEnd := time.Unix(h, 0).Add(time.Hour)
		age := now.Sub(hourEnd)
		for model, t := range m {
			// A rolling window counts a model's hour while the latest record there is
			// inside it, so the 7-day totals are the sum of the models listed for 7 days.
			// The 30-day window counts every hour that ends inside it: the hours retention
			// keeps.
			since := now.Sub(t.last)
			for name, d := range windows {
				in := since < d
				if d == retention {
					in = age < d
				}
				if in {
					w := u.Windows[name]
					w.add(t.Totals)
					u.Windows[name] = w
				}
			}
			if since < 7*24*time.Hour {
				mt := models[model]
				if mt == nil {
					mt = &ModelTotals{Model: model}
					models[model] = mt
				}
				mt.add(t.Totals)
				if t.last.After(mt.LastUsed) {
					mt.LastUsed = t.last.UTC()
				}
			}
			if age < retention {
				day := time.Unix(h, 0).UTC().Format("2006-01-02")
				dt := days[day]
				if dt == nil {
					dt = &DayTotals{Day: day}
					days[day] = dt
				}
				dt.add(t.Totals)
				if unit == "tokens" {
					if dt.Models == nil {
						dt.Models = make(map[string]Totals)
					}
					sum := dt.Models[model]
					sum.add(t.Totals)
					dt.Models[model] = sum
				}
			}
		}
	}
	for name := range windows {
		if _, ok := u.Windows[name]; !ok {
			u.Windows[name] = Totals{}
		}
	}
	for _, mt := range models {
		u.Models7d = append(u.Models7d, *mt)
	}
	// Most recently used first, so a model that has gone out of use sinks to the end and
	// leaves the list once its last use is seven days old.
	sort.Slice(u.Models7d, func(i, j int) bool {
		a, b := u.Models7d[i], u.Models7d[j]
		if !a.LastUsed.Equal(b.LastUsed) {
			return a.LastUsed.After(b.LastUsed)
		}
		return a.Model < b.Model
	})
	for _, t := range days {
		u.Daily = append(u.Daily, *t)
	}
	sort.Slice(u.Daily, func(i, j int) bool { return u.Daily[i].Day < u.Daily[j].Day })
	if !last.IsZero() {
		l := last.UTC()
		u.LastActivity = &l
	}
	return u
}
