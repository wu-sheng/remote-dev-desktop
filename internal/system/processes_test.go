package system

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseProcStat(t *testing.T) {
	// A name may hold spaces and parentheses: it runs to the last ")".
	line := "4242 (tmux: a) b) S 1 4242 4242 0 -1 4194560 2539 0 0 0 150 50 0 0 20 0 3 0 777 12345678 2048 18446744073709551615 1 1 0 0 0 0 0 0 0 0 0 0 17 3 0 0 0 0 0\n"
	p, err := parseProcStat([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	if p.name != "tmux: a) b" || p.state != "S" || p.ticks != 200 || p.threads != 3 || p.start != 777 || p.rss != 2048 {
		t.Errorf("got %+v", p)
	}
	for _, bad := range []string{"", "1 tmux S 1", "1 (x) S 1 2 3"} {
		if _, err := parseProcStat([]byte(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

// fakeProcs is a made-up /proc with processes whose CPU time the test sets.
type fakeProcs struct {
	t     *testing.T
	dir   string
	now   time.Time
	slept int
	// between runs while list sleeps, as other processes keep running
	between func()
}

func newFakeProcs(t *testing.T) *fakeProcs {
	return &fakeProcs{t: t, dir: t.TempDir(), now: time.Unix(1_800_000_000, 0)}
}

func (f *fakeProcs) proc(pid int, name string, ticks, start, rssPages uint64) {
	writeFile(f.t, filepath.Join(f.dir, strconv.Itoa(pid), "stat"),
		fmt.Sprintf("%d (%s) S 1 1 1 0 -1 0 0 0 0 0 %d 0 0 0 20 0 1 0 %d 1000 %d 0 0\n", pid, name, ticks, start, rssPages))
}

func (f *fakeProcs) reader() *topReader {
	return &topReader{proc: f.dir, pageSize: 4096, now: func() time.Time { return f.now },
		sleep: func(_ context.Context, d time.Duration) error {
			f.slept++
			f.now = f.now.Add(d)
			if f.between != nil {
				f.between()
			}
			return nil
		}}
}

func names3(l ProcessList) string {
	var out []string
	for _, p := range l.Processes {
		out = append(out, fmt.Sprintf("%s:%g", p.Name, p.CPU))
	}
	return strings.Join(out, " ")
}

func TestTopProcesses(t *testing.T) {
	f := newFakeProcs(t)
	f.proc(1, "systemd", 1000, 1, 3000)
	f.proc(200, "node", 5000, 50, 250000)
	f.proc(300, "claude", 7000, 60, 100000)
	writeFile(t, filepath.Join(f.dir, "self", "stat"), "not a pid\n")
	// The command line and environment are never read.
	writeFile(t, filepath.Join(f.dir, "200", "cmdline"), "node\x00--token=SECRET-CMDLINE\x00")
	writeFile(t, filepath.Join(f.dir, "200", "environ"), "API_KEY=SECRET-ENV\x00")
	r := f.reader()

	// First call: two readings a second apart.
	f.between = func() {
		f.proc(200, "node", 5150, 50, 250000)   // 1.5 CPUs
		f.proc(300, "claude", 7020, 60, 100000) // 0.2 CPUs
		f.proc(400, "make", 30, 900, 1000)      // started since: all its time counts
	}
	l, err := r.list(context.Background(), "cpu", 10)
	if err != nil {
		t.Fatal(err)
	}
	if f.slept != 1 || l.IntervalSeconds != 1 || l.Total != 4 || l.Sort != "cpu" {
		t.Errorf("list = %+v, slept %d", l, f.slept)
	}
	if got := names3(l); got != "node:150 make:30 claude:20 systemd:0" {
		t.Errorf("by cpu: %s", got)
	}
	me, _ := user.Current()
	if p := l.Processes[0]; p.PID != 200 || p.Memory != 250000*4096 || p.State != "S" || p.Threads != 1 || (me != nil && p.User != me.Username) {
		t.Errorf("node = %+v (I am %v)", p, me)
	}
	out, _ := json.Marshal(l)
	if strings.Contains(string(out), "SECRET") {
		t.Errorf("the list carries a command line or environment: %s", out)
	}

	// Asked again within two seconds, by memory and fewer: the same readings, sorted again.
	f.between = nil
	f.now = f.now.Add(time.Second)
	f.proc(200, "node", 99999, 50, 250000)
	l, _ = r.list(context.Background(), "memory", 2)
	if f.slept != 1 || len(l.Processes) != 2 || l.Processes[0].Name != "node" || l.Processes[1].Name != "claude" || l.Processes[0].CPU != 150 {
		t.Errorf("reused: %+v", l)
	}

	// Five seconds after the last reading: the interval since it, no wait. A pid reused by a
	// new process counts all of the new process's time.
	f.now = f.now.Add(4 * time.Second)
	f.proc(200, "node", 5150+500, 50, 250000)
	f.proc(300, "rust-analyzer", 100, 5000, 2000)
	l, _ = r.list(context.Background(), "cpu", 10)
	if f.slept != 1 || l.IntervalSeconds != 5 {
		t.Errorf("interval = %v, slept %d", l.IntervalSeconds, f.slept)
	}
	// Equal CPU shares go by memory.
	if got := names3(l); got != "node:100 rust-analyzer:20 systemd:0 make:0" {
		t.Errorf("after 5s: %s", got)
	}

	// A minute later the last reading is too old to measure from: a fresh second.
	f.now = f.now.Add(time.Minute)
	if l, _ = r.list(context.Background(), "cpu", 10); f.slept != 2 || l.IntervalSeconds != 1 {
		t.Errorf("stale: interval %v, slept %d", l.IntervalSeconds, f.slept)
	}
}

func TestTopProcessesErrors(t *testing.T) {
	f := newFakeProcs(t)
	if _, err := f.reader().list(context.Background(), "cpu", 10); err == nil {
		t.Error("no processes: no error")
	}
	f.proc(1, "init", 1, 1, 1)
	r := f.reader()
	r.sleep = func(ctx context.Context, d time.Duration) error { return context.Canceled }
	if _, err := r.list(context.Background(), "cpu", 10); err == nil {
		t.Error("a cancelled wait: no error")
	}
	if err := os.RemoveAll(f.dir); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reader().list(context.Background(), "cpu", 10); err == nil {
		t.Error("no /proc: no error")
	}
}
