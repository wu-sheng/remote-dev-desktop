package usage

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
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
	cmd := exec.CommandContext(ctx, bin, "usage", "--json")
	cmd.Dir = os.TempDir()
	cmd.Env = cleanEnv()
	out, err := cmd.Output()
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
			w := Window{Name: g.Name + " · " + name, ResetsAt: b.ResetTime}
			if b.RemainingFraction != nil {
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
