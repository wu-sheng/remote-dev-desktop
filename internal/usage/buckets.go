package usage

import (
	"sort"
	"time"
)

// retention is how far back usage is kept and reported.
const retention = 30 * 24 * time.Hour

// buckets holds usage per UTC hour and model.
type buckets map[int64]map[string]*Totals

func (b buckets) add(at time.Time, model string, t Totals) {
	if model == "" {
		model = "unknown"
	}
	h := at.UTC().Truncate(time.Hour).Unix()
	m := b[h]
	if m == nil {
		m = map[string]*Totals{}
		b[h] = m
	}
	cur := m[model]
	if cur == nil {
		cur = &Totals{}
		m[model] = cur
	}
	cur.add(t)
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
	models := map[string]*Totals{}
	days := map[string]*Totals{}
	for _, b := range sources {
		for h, m := range b {
			if time.Unix(h, 0).After(now) {
				continue // dated in the future (clock skew); the current hour still counts
			}
			hourEnd := time.Unix(h, 0).Add(time.Hour)
			age := now.Sub(hourEnd)
			for model, t := range m {
				for name, d := range windows {
					// An hour bucket counts for a window when it ends inside it.
					if age < d {
						w := u.Windows[name]
						w.add(*t)
						u.Windows[name] = w
					}
				}
				if age < 7*24*time.Hour {
					mt := models[model]
					if mt == nil {
						mt = &Totals{}
						models[model] = mt
					}
					mt.add(*t)
				}
				if age < retention {
					day := time.Unix(h, 0).UTC().Format("2006-01-02")
					dt := days[day]
					if dt == nil {
						dt = &Totals{}
						days[day] = dt
					}
					dt.add(*t)
				}
			}
		}
	}
	for name := range windows {
		if _, ok := u.Windows[name]; !ok {
			u.Windows[name] = Totals{}
		}
	}
	for model, t := range models {
		u.Models7d = append(u.Models7d, ModelTotals{Model: model, Totals: *t})
	}
	sort.Slice(u.Models7d, func(i, j int) bool {
		a, b := u.Models7d[i], u.Models7d[j]
		if a.Credits != b.Credits {
			return a.Credits > b.Credits
		}
		return a.Output+a.Input > b.Output+b.Input
	})
	for day, t := range days {
		u.Daily = append(u.Daily, DayTotals{Day: day, Totals: *t})
	}
	sort.Slice(u.Daily, func(i, j int) bool { return u.Daily[i].Day < u.Daily[j].Day })
	if !last.IsZero() {
		l := last.UTC()
		u.LastActivity = &l
	}
	return u
}
