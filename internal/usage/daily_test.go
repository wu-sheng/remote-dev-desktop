package usage

import (
	"testing"
	"time"
)

func TestDailyModelTotals(t *testing.T) {
	now := time.Date(2026, 2, 1, 1, 32, 0, 0, time.UTC)
	a, b := buckets{}, buckets{}
	a.add(now.Add(-retention-time.Hour), "expired", Totals{Input: 100})
	a.add(now.Add(-retention), "oldest", Totals{Input: 9})
	a.add(now.Add(-2*time.Hour), "m", Totals{Output: 8})
	a.add(now.Add(-time.Hour), "m", Totals{Input: 1})
	a.add(now, "m", Totals{CacheWrite: 3})
	b.add(now, "m", Totals{CacheRead: 4})
	b.add(now, "n", Totals{Output: 7, Reasoning: 6})
	u := summarize(now, "tokens", []buckets{a, b}, now)
	if len(u.Daily) != 3 || u.Daily[2].Day != "2026-02-01" || u.Daily[2].Models["m"] != (Totals{Input: 1, CacheWrite: 3, CacheRead: 4}) {
		t.Fatalf("unexpected dates or counts: %+v", u.Daily)
	}
	var sum Totals
	for _, d := range u.Daily {
		var daily Totals
		for _, m := range d.Models {
			daily.add(m)
		}
		if daily != d.Totals {
			t.Errorf("%s model totals differ from account totals", d.Day)
		}
		sum.add(daily)
	}
	if sum != u.Windows["30d"] || sum.Input != 10 {
		t.Errorf("unexpected rolling totals: %+v", sum)
	}
	if summarize(now, "credits", []buckets{a}, now).Daily[0].Models != nil {
		t.Error("credits included in token breakdown")
	}
}
