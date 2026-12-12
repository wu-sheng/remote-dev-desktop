package system

// Top processes, read only when asked: each process's short name, owner, CPU share and
// resident memory, from /proc/<pid>/stat and the owner of /proc/<pid>. No command line,
// environment or other per-process file is read, and none of it needs more than a user's
// rights.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Process is one process of the list.
type Process struct {
	PID     int     `json:"pid"`
	Name    string  `json:"name"` // the kernel's short name for it (comm), at most 15 bytes
	User    string  `json:"user"` // its owner's user name, or the user id with no name
	State   string  `json:"state"`
	Threads int     `json:"threads"`
	CPU     float64 `json:"cpu"`    // percent of one CPU over the interval, as top shows it: 200 is two CPUs
	Memory  uint64  `json:"memory"` // resident memory, bytes
}

// ProcessList is the answer to GET /desk-api/system/processes.
type ProcessList struct {
	Sort            string    `json:"sort"` // cpu or memory
	At              int64     `json:"at"`   // Unix milliseconds
	IntervalSeconds float64   `json:"interval_seconds"`
	Total           int       `json:"total"` // the processes seen
	Processes       []Process `json:"processes"`
}

// clockTicks is USER_HZ, the unit of /proc's CPU times: 100 on every architecture Go runs on.
const clockTicks = 100

const (
	topDefault = 10
	topMax     = 30
	maxPIDs    = 32768 // the most processes one reading looks at
	// A list asked for within topReuse of the last one is answered from the same readings;
	// one asked for after topStale measures a fresh topFirst-long interval.
	topReuse = 2 * time.Second
	topStale = 30 * time.Second
	topFirst = time.Second
)

// procStat is what one /proc/<pid>/stat says, and the process's owner.
type procStat struct {
	name    string
	state   string
	ticks   uint64 // user and system CPU time
	threads int
	start   uint64 // clock ticks after boot: a reused pid has another
	rss     uint64 // pages
	uid     uint32
	hasUID  bool
}

// parseProcStat reads /proc/<pid>/stat. The name is between the first "(" and the last ")",
// as it may hold spaces and parentheses itself.
func parseProcStat(data []byte) (procStat, error) {
	s := string(data)
	open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || end < open {
		return procStat{}, errors.New("stat: no name")
	}
	f := strings.Fields(s[end+1:])
	if len(f) < 22 {
		return procStat{}, errors.New("stat: short")
	}
	// f[0] is field 3 of proc(5): state; f[11] utime, f[12] stime, f[17] num_threads,
	// f[19] starttime, f[21] rss.
	num := func(i int) uint64 {
		v, _ := strconv.ParseUint(f[i], 10, 64)
		return v
	}
	threads, _ := strconv.Atoi(f[17])
	return procStat{name: s[open+1 : end], state: f[0], ticks: num(11) + num(12), threads: threads, start: num(19), rss: num(21)}, nil
}

// procReading is every process at one moment, by pid.
type procReading struct {
	at    time.Time
	procs map[int]procStat
}

// readProcesses reads every process the user can see. A process that ends while it is read
// is left out.
func readProcesses(proc string, now time.Time) (*procReading, error) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return nil, err
	}
	r := &procReading{at: now, procs: map[int]procStat{}}
	for _, e := range entries {
		if len(r.procs) == maxPIDs {
			break
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		dir := filepath.Join(proc, e.Name())
		data, err := os.ReadFile(filepath.Join(dir, "stat"))
		if err != nil {
			continue
		}
		ps, err := parseProcStat(data)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(dir); err == nil {
			ps.uid, ps.hasUID = ownerOf(fi)
		}
		r.procs[pid] = ps
	}
	if len(r.procs) == 0 {
		return nil, fmt.Errorf("%s: no processes readable", proc)
	}
	return r, nil
}

// topReader answers process lists. Concurrent requests share its readings: one reads while
// the others wait, then they answer from the same pair.
type topReader struct {
	proc     string
	now      func() time.Time
	sleep    func(context.Context, time.Duration) error
	pageSize uint64

	mu        sync.Mutex
	prev, cur *procReading // the newest interval
	users     map[uint32]string
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// list answers the top processes by CPU or memory. CPU shares cover the time since the
// reading before: the last request's, when it is recent, or else one taken a second ago.
func (t *topReader) list(ctx context.Context, by string, limit int) (ProcessList, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if t.cur == nil || now.Sub(t.cur.at) < 0 || now.Sub(t.cur.at) >= topReuse {
		base := t.cur
		if base == nil || now.Sub(base.at) < 0 || now.Sub(base.at) > topStale {
			var err error
			if base, err = readProcesses(t.proc, now); err != nil {
				return ProcessList{}, err
			}
			if err := t.sleep(ctx, topFirst); err != nil {
				return ProcessList{}, err
			}
			now = t.now()
		}
		cur, err := readProcesses(t.proc, now)
		if err != nil {
			return ProcessList{}, err
		}
		t.prev, t.cur = base, cur
	}
	return t.top(by, limit), nil
}

func (t *topReader) top(by string, limit int) ProcessList {
	sec := t.cur.at.Sub(t.prev.at).Seconds()
	all := make([]Process, 0, len(t.cur.procs))
	for pid, p := range t.cur.procs {
		// A process not in the reading before (or a reused pid) started since: all its time
		// falls within the interval.
		ticks := p.ticks
		if q, ok := t.prev.procs[pid]; ok && q.start == p.start {
			ticks -= min(q.ticks, ticks)
		}
		cpu := 0.0
		if sec > 0 {
			cpu = round2(float64(ticks) / clockTicks / sec * 100)
		}
		all = append(all, Process{PID: pid, Name: p.name, User: t.userName(p), State: p.state, Threads: p.threads,
			CPU: cpu, Memory: p.rss * t.pageSize})
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if by == "memory" && a.Memory != b.Memory {
			return a.Memory > b.Memory
		}
		if a.CPU != b.CPU {
			return a.CPU > b.CPU
		}
		if a.Memory != b.Memory {
			return a.Memory > b.Memory
		}
		return a.PID < b.PID
	})
	return ProcessList{Sort: by, At: t.cur.at.UnixMilli(), IntervalSeconds: round2(sec), Total: len(all),
		Processes: all[:min(limit, len(all))]}
}

// userName names a process's owner, keeping the names it looked up.
func (t *topReader) userName(p procStat) string {
	if !p.hasUID {
		return ""
	}
	if name, ok := t.users[p.uid]; ok {
		return name
	}
	id := strconv.FormatUint(uint64(p.uid), 10)
	name := id
	if u, err := user.LookupId(id); err == nil && u.Username != "" {
		name = u.Username
	}
	if t.users == nil || len(t.users) >= 1024 {
		t.users = map[uint32]string{}
	}
	t.users[p.uid] = name
	return name
}
