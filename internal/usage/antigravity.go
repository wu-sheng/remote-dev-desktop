package usage

import (
	"context"
	"encoding/json"
	"time"
)

// agyUsage is the JSON of `agy usage --json`.
type agyUsage struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Command  struct {
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					ID                string     `json:"id"`
					Name              string     `json:"name"`
					Description       string     `json:"description"`
					Window            string     `json:"window"`
					Disabled          bool       `json:"disabled"`
					RemainingFraction *float64   `json:"remaining_fraction"`
					ResetTime         *time.Time `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// fetchAntigravityQuota runs `agy usage --json`. Models in a group share a weekly and a
// 5-hour limit; the CLI reports what remains, so used = 1 - remaining.
func fetchAntigravityQuota(ctx context.Context, bin string, now func() time.Time) *Quota {
	q := &Quota{Source: "agy usage", FetchedAt: now()}
	out, err := runCLI(ctx, bin, []string{"usage", "--json"})
	var u agyUsage
	if jerr := json.Unmarshal(out, &u); jerr != nil {
		q.Error = errText(err, jerr)
		return q
	}
	if u.Status != "" && u.Status != "SUCCESS" {
		q.Error = u.Status + ": " + firstLine(u.Response)
		return q
	}
	q.Windows = antigravityWindows(u)
	if len(q.Windows) == 0 {
		q.Error = "no quota groups in agy output"
	}
	return q
}

var agyWindowNames = map[string]string{"weekly": "week", "5h": "5-hour", "five_hour": "5-hour", "5_hour": "5-hour"}

func antigravityWindows(u agyUsage) []Window {
	var ws []Window
	for _, g := range u.Command.Data.Groups {
		for _, b := range g.Buckets {
			name := agyWindowNames[b.Window]
			if name == "" {
				name = b.Window
			}
			if name == "" {
				name = b.Name
			}
			w := Window{Name: g.Name + " · " + name, Headline: name == "week", ResetsAt: b.ResetTime}
			// A disabled bucket still reports a remaining fraction (1), but does not apply:
			// a group past its weekly limit has its 5-hour limit switched off.
			if b.RemainingFraction != nil && !b.Disabled {
				used := (1 - *b.RemainingFraction) * 100
				w.UsedPercent = &used
			} else {
				w.Detail = "not in effect"
			}
			if w.UsedPercent != nil && *w.UsedPercent >= 100 {
				w.Detail = firstLine(b.Description)
			}
			ws = append(ws, w)
		}
	}
	return ws
}
