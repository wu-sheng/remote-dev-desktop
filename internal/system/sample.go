package system

// Sampling: a reading of every source, turned into a sample of rates and gauges, and the
// short history of samples the panel draws its charts from.

import (
	"crypto/rand"
	"encoding/hex"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// CPU is the share of all CPUs' time over a sample's interval, in percent: Used is user,
// nice, system, irq and softirq time; IOWait is idle time with I/O outstanding; Steal is
// time the hypervisor gave to other guests. The rest is idle.
type CPU struct {
	Used   float64 `json:"used"`
	IOWait float64 `json:"iowait"`
	Steal  float64 `json:"steal"`
}

// DiskRates is the physical disks' throughput over a sample's interval, in bytes per second.
type DiskRates struct {
	Read  float64 `json:"read"`
	Write float64 `json:"write"`
}

// NetRates is the physical network interfaces' throughput over a sample's interval, in
// bytes per second.
type NetRates struct {
	Receive  float64 `json:"receive"`
	Transmit float64 `json:"transmit"`
}

// Sample is one point of the charts. Rates cover the time since the sample before; a sample
// that starts a run (the first one, or the first after nobody watched for a while) has none.
// A rate is also null when its source could not be read, has nothing to count, or every
// counter it sums was reset since the sample before.
type Sample struct {
	Seq    int64              `json:"seq"`
	T      int64              `json:"t"` // when it was taken, Unix milliseconds
	Start  bool               `json:"start,omitempty"`
	CPU    *CPU               `json:"cpu"`
	Memory *Memory            `json:"memory"`
	Disk   *DiskRates         `json:"disk"`
	Net    *NetRates          `json:"net"`
	FS     map[string]float64 `json:"fs"` // used percent (df's Use%) by mount point
}

// Host is the newest reading's host-wide numbers.
type Host struct {
	CPUs          int       `json:"cpus"`
	Load          []float64 `json:"load"` // 1, 5 and 15 minute load averages; null when unknown
	UptimeSeconds float64   `json:"uptime_seconds"`
}

// Counted names the devices the disk and network rates sum, so the panel can say what
// it counts.
type Counted struct {
	Disks      []string `json:"disks"`
	Interfaces []string `json:"interfaces"`
}

// Report is the answer to GET /desk-api/system: the newest reading's gauges and the samples
// a client does not have yet.
type Report struct {
	Run           string            `json:"run"` // this server's sample numbering; a new one restarts it
	EverySeconds  float64           `json:"every_seconds"`
	WindowSeconds float64           `json:"window_seconds"`
	Now           int64             `json:"now"`
	Host          Host              `json:"host"`
	Counted       Counted           `json:"counted"`
	Filesystems   []Filesystem      `json:"filesystems"`
	Samples       []Sample          `json:"samples"`
	Errors        map[string]string `json:"errors,omitempty"` // by source: cpu, memory, disk, net, filesystems
}

// reading is one look at every source: the counters rates are taken from, and the gauges.
// A source that failed has its error in errors and its fields nil.
type reading struct {
	at     time.Time
	cpu    *cpuTimes
	cpus   int
	memory *Memory
	disks  map[string]byteCounters // the counted disks only
	nets   map[string]byteCounters // the counted interfaces only
	fs     []Filesystem
	load   []float64
	uptime float64
	errors map[string]string
}

// readAll takes a reading of the host.
func readAll(proc, sys string, statfs func(string) (fsSpace, error), now time.Time) *reading {
	r := &reading{at: now, errors: map[string]string{}}
	fail := func(source string, err error) { r.errors[source] = err.Error() }

	if data, err := os.ReadFile(filepath.Join(proc, "stat")); err != nil {
		fail("cpu", err)
	} else if t, n, err := parseStat(data); err != nil {
		fail("cpu", err)
	} else {
		r.cpu, r.cpus = &t, n
	}
	if data, err := os.ReadFile(filepath.Join(proc, "meminfo")); err != nil {
		fail("memory", err)
	} else if m, err := parseMeminfo(data); err != nil {
		fail("memory", err)
	} else {
		r.memory = &m
	}
	if all, counted, err := countedCounters(filepath.Join(proc, "diskstats"), parseDiskstats, func() (map[string]bool, error) { return physicalDisks(sys) }); err != nil {
		fail("disk", err)
	} else {
		r.disks = pick(all, counted)
	}
	if all, counted, err := countedCounters(filepath.Join(proc, "net", "dev"), parseNetDev, func() (map[string]bool, error) { return physicalInterfaces(sys) }); err != nil {
		fail("net", err)
	} else {
		r.nets = pick(all, counted)
	}
	if fs, err := readFilesystems(proc, statfs); err != nil {
		fail("filesystems", err)
	} else {
		r.fs = fs
	}
	// The load and uptime are extras: without them the panel just does not show them.
	if data, err := os.ReadFile(filepath.Join(proc, "loadavg")); err == nil {
		r.load, _ = parseLoadavg(data)
	}
	if data, err := os.ReadFile(filepath.Join(proc, "uptime")); err == nil {
		r.uptime, _ = parseUptime(data)
	}
	return r
}

// countedCounters reads a counter file and which of its devices count.
func countedCounters(path string, parse func([]byte) (map[string]byteCounters, error), counted func() (map[string]bool, error)) (map[string]byteCounters, map[string]bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	all, err := parse(data)
	if err != nil {
		return nil, nil, err
	}
	which, err := counted()
	if err != nil {
		return nil, nil, err
	}
	return all, which, nil
}

func pick(all map[string]byteCounters, which map[string]bool) map[string]byteCounters {
	out := map[string]byteCounters{}
	for name, c := range all {
		if which[name] {
			out[name] = c
		}
	}
	return out
}

// sampleOf makes a sample of cur. Rates are the counters' change since prev over the time
// between the two readings (the monotonic clock's, so a wall clock change does not skew
// them). With no reading before, or one more than maxGap before, the sample starts a run.
func sampleOf(prev, cur *reading, maxGap time.Duration) Sample {
	s := Sample{T: cur.at.UnixMilli(), Memory: cur.memory, FS: map[string]float64{}}
	for _, f := range cur.fs {
		s.FS[f.Mount] = round2(f.usedPercent())
	}
	var dt time.Duration
	if prev != nil {
		dt = cur.at.Sub(prev.at)
	}
	if prev == nil || dt <= 0 || dt > maxGap {
		s.Start = true
		return s
	}
	sec := dt.Seconds()
	s.CPU = cpuShares(prev.cpu, cur.cpu)
	if read, written, ok := rates(prev.disks, cur.disks, sec); ok {
		s.Disk = &DiskRates{Read: read, Write: written}
	}
	if rx, tx, ok := rates(prev.nets, cur.nets, sec); ok {
		s.Net = &NetRates{Receive: rx, Transmit: tx}
	}
	return s
}

// cpuShares is how the CPUs spent the time between two readings. A counter that went down
// (CPUs taken offline change the sums) gives no answer for the interval.
func cpuShares(prev, cur *cpuTimes) *CPU {
	if prev == nil || cur == nil {
		return nil
	}
	p := []uint64{prev.user, prev.nice, prev.system, prev.idle, prev.iowait, prev.irq, prev.softirq, prev.steal}
	c := []uint64{cur.user, cur.nice, cur.system, cur.idle, cur.iowait, cur.irq, cur.softirq, cur.steal}
	for i := range p {
		if c[i] < p[i] {
			return nil
		}
	}
	total := float64(cur.total() - prev.total())
	if total == 0 {
		return nil
	}
	used := (cur.user - prev.user) + (cur.nice - prev.nice) + (cur.system - prev.system) + (cur.irq - prev.irq) + (cur.softirq - prev.softirq)
	share := func(ticks uint64) float64 { return round2(float64(ticks) / total * 100) }
	return &CPU{Used: share(used), IOWait: share(cur.iowait - prev.iowait), Steal: share(cur.steal - prev.steal)}
}

// rates sums the devices' bytes per second between two readings. Only devices in both
// readings count; a device whose counter went down (it was removed and added again, or the
// counter wrapped) is left out of this interval and counts again from the next. With no
// device to sum, there is no rate.
func rates(prev, cur map[string]byteCounters, sec float64) (in, out float64, ok bool) {
	if prev == nil || cur == nil || sec <= 0 {
		return 0, 0, false
	}
	for name, c := range cur {
		p, seen := prev[name]
		if !seen || c.in < p.in || c.out < p.out {
			continue
		}
		in += float64(c.in - p.in)
		out += float64(c.out - p.out)
		ok = true
	}
	return math.Round(in / sec), math.Round(out / sec), ok
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// firstRateAfter is how soon after a run starts the next sample may be taken, so the panel
// shows rates a second after it opens instead of a whole interval later.
const firstRateAfter = time.Second

// sampler keeps the samples. It reads the host only when a client asks and the newest sample
// is due for a successor, so nothing is read while nobody watches, and any number of clients
// share one series of samples.
type sampler struct {
	proc, sys string
	statfs    func(string) (fsSpace, error)
	every     time.Duration
	window    time.Duration
	now       func() time.Time

	mu    sync.Mutex
	run   string
	seq   int64
	ring  []Sample // oldest first, at most limit
	limit int
	last  *reading
}

func newSampler(proc, sys string, statfs func(string) (fsSpace, error), every, window time.Duration, now func() time.Time) *sampler {
	var id [8]byte
	_, _ = rand.Read(id[:])
	return &sampler{proc: proc, sys: sys, statfs: statfs, every: every, window: window, now: now,
		run: hex.EncodeToString(id[:]), limit: int(window/minGap(every)) + 2}
}

// minGap is the least time between samples: a little under the interval, so a client that
// asks every interval gets a new sample each time despite network jitter.
func minGap(every time.Duration) time.Duration { return every - every/5 }

// due says whether a new sample should be taken now.
func (s *sampler) due(now time.Time) bool {
	if s.last == nil {
		return true
	}
	age, gap := now.Sub(s.last.at), minGap(s.every)
	if s.ring[len(s.ring)-1].Start {
		gap = min(gap, firstRateAfter)
	}
	return age < 0 || age >= gap
}

func (s *sampler) take(now time.Time) {
	cur := readAll(s.proc, s.sys, s.statfs, now)
	smp := sampleOf(s.last, cur, 3*s.every)
	s.seq++
	smp.Seq = s.seq
	if len(s.ring) == s.limit {
		copy(s.ring, s.ring[1:])
		s.ring = s.ring[:len(s.ring)-1]
	}
	s.ring = append(s.ring, smp)
	s.last = cur
}

// report takes a sample when one is due and answers with the newest reading's gauges and the
// samples within the window newer than since; a client of another run gets all of them.
func (s *sampler) report(run string, since int64) Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.due(now) {
		s.take(now)
	}
	if run != s.run {
		since = 0
	}
	r := Report{Run: s.run, EverySeconds: s.every.Seconds(), WindowSeconds: s.window.Seconds(), Now: now.UnixMilli(),
		Samples: []Sample{}, Filesystems: []Filesystem{}}
	from := now.Add(-s.window).UnixMilli()
	for _, smp := range s.ring {
		if smp.Seq > since && smp.T >= from {
			r.Samples = append(r.Samples, smp)
		}
	}
	last := s.last
	r.Host = Host{CPUs: last.cpus, Load: last.load, UptimeSeconds: math.Round(last.uptime)}
	r.Counted = Counted{Disks: names(last.disks), Interfaces: names(last.nets)}
	if last.fs != nil {
		r.Filesystems = last.fs
	}
	if len(last.errors) > 0 {
		r.Errors = last.errors
	}
	return r
}

func names(m map[string]byteCounters) []string {
	out := make([]string, 0, len(m))
	for name := range m {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
