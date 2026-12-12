package system

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeHost is a made-up /proc and /sys: one physical disk (sda, with a partition, an LVM
// volume and a loop device on top) and one physical interface (ens4, beside loopback, a
// bridge and a veth), with counters the test sets.
type fakeHost struct {
	t         *testing.T
	proc, sys string
	now       time.Time
	space     map[string]fsSpace
}

func newFakeHost(t *testing.T) *fakeHost {
	root := t.TempDir()
	h := &fakeHost{t: t, proc: filepath.Join(root, "proc"), sys: filepath.Join(root, "sys"), now: time.Unix(1_800_000_000, 0),
		space: map[string]fsSpace{"/": {size: 1000 << 20, free: 400 << 20, avail: 350 << 20}, "/boot": {size: 100 << 20, free: 90 << 20, avail: 85 << 20}}}
	symlink(t, "../devices/pci0000:00/0000:00:03.0/block/sda", filepath.Join(h.sys, "block", "sda"))
	symlink(t, "../devices/virtual/block/dm-0", filepath.Join(h.sys, "block", "dm-0"))
	symlink(t, "../devices/virtual/block/loop0", filepath.Join(h.sys, "block", "loop0"))
	net := filepath.Join(h.sys, "class", "net")
	symlink(t, "../../../virtio1", filepath.Join(net, "ens4", "device"))
	writeFile(t, filepath.Join(net, "lo", "type"), "772\n")
	writeFile(t, filepath.Join(net, "docker0", "bridge", "bridge_id"), "8000.0242\n")
	writeFile(t, filepath.Join(net, "veth1", "type"), "1\n")
	writeFile(t, filepath.Join(h.proc, "self", "mountinfo"), "27 1 8:1 / / rw - ext4 /dev/sda1 rw\n40 27 8:13 / /boot rw - ext4 /dev/sda13 rw\n34 27 0:28 / /tmp rw - tmpfs tmpfs rw\n")
	writeFile(t, filepath.Join(h.proc, "loadavg"), "0.50 0.40 0.30 1/200 1234\n")
	writeFile(t, filepath.Join(h.proc, "uptime"), "3600.4 7000.0\n")
	h.memory(8<<20, 6<<20)
	h.set(cpuTimes{user: 1000, system: 500, idle: 8000, iowait: 100}, byteCounters{}, byteCounters{})
	return h
}

func (h *fakeHost) memory(totalKB, availKB uint64) {
	writeFile(h.t, filepath.Join(h.proc, "meminfo"), fmt.Sprintf("MemTotal: %d kB\nMemFree: 1 kB\nMemAvailable: %d kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n", totalKB, availKB))
}

// set writes the CPU times and sda's and ens4's byte counters. The partition, the LVM volume
// and the loop device repeat sda's I/O, and the loopback, bridge and veth repeat ens4's
// traffic, as they would on a real host: counting any of them would count it twice.
func (h *fakeHost) set(c cpuTimes, disk, nic byteCounters) {
	writeFile(h.t, filepath.Join(h.proc, "stat"), fmt.Sprintf("cpu  %d %d %d %d %d %d %d %d 0 0\ncpu0 0 0 0 0\ncpu1 0 0 0 0\n",
		c.user, c.nice, c.system, c.idle, c.iowait, c.irq, c.softirq, c.steal))
	var ds string
	for _, d := range []string{"8 0 sda", "8 1 sda1", "253 0 dm-0", "7 0 loop0"} {
		ds += fmt.Sprintf("%s 1 0 %d 0 1 0 %d 0 0 0 0\n", d, disk.in/512, disk.out/512)
	}
	writeFile(h.t, filepath.Join(h.proc, "diskstats"), ds)
	nd := "Inter-|   Receive |  Transmit\n face |bytes packets|bytes packets\n"
	for _, n := range []string{"lo", "ens4", "docker0", "veth1"} {
		nd += fmt.Sprintf("%s: %d 0 0 0 0 0 0 0 %d 0 0 0 0 0 0 0\n", n, nic.in, nic.out)
	}
	writeFile(h.t, filepath.Join(h.proc, "net", "dev"), nd)
}

func (h *fakeHost) statfs(p string) (fsSpace, error) {
	if sp, ok := h.space[p]; ok {
		return sp, nil
	}
	return fsSpace{}, fmt.Errorf("statfs %s: no such mount", p)
}

func (h *fakeHost) module() *Module {
	return New(Options{Proc: h.proc, Sys: h.sys, Now: func() time.Time { return h.now }, statfs: h.statfs})
}

func (h *fakeHost) advance(d time.Duration) { h.now = h.now.Add(d) }

func seqs(r Report) []int64 {
	out := []int64{}
	for _, s := range r.Samples {
		out = append(out, s.Seq)
	}
	return out
}

func TestSamplerSnapshotThenRates(t *testing.T) {
	h := newFakeHost(t)
	s := h.module().samples

	// The first call answers at once with a reading: gauges, no rates yet.
	r := s.report("", 0)
	if len(r.Samples) != 1 || !r.Samples[0].Start || r.Samples[0].CPU != nil || r.Samples[0].Disk != nil || r.Samples[0].Net != nil {
		t.Fatalf("first report: %+v", r.Samples)
	}
	first := r.Samples[0]
	if first.Memory == nil || first.Memory.Total != 8<<30 || first.Memory.Used != 2<<30 {
		t.Errorf("memory = %+v", first.Memory)
	}
	if first.FS["/"] != 63.16 || first.FS["/boot"] != 10.53 || len(first.FS) != 2 {
		t.Errorf("fs = %v", first.FS)
	}
	if r.Host.CPUs != 2 || r.Host.UptimeSeconds != 3600 || len(r.Host.Load) != 3 {
		t.Errorf("host = %+v", r.Host)
	}
	if fmt.Sprint(r.Counted.Disks, r.Counted.Interfaces) != "[sda] [ens4]" {
		t.Errorf("counted = %+v", r.Counted)
	}
	if len(r.Filesystems) != 2 || r.Errors != nil || r.EverySeconds != 5 || r.WindowSeconds != 900 || r.Run == "" {
		t.Errorf("report = %+v", r)
	}

	// Asked again at once: the same sample. A second after a run starts, the first rates.
	h.advance(500 * time.Millisecond)
	if r := s.report(r.Run, 1); len(r.Samples) != 0 {
		t.Fatalf("a sample half a second later: %v", seqs(r))
	}
	h.advance(500 * time.Millisecond)
	h.set(cpuTimes{user: 1150, system: 550, idle: 8270, iowait: 110, steal: 20}, byteCounters{in: 1 << 20, out: 3 << 20}, byteCounters{in: 4000, out: 2000})
	r = s.report(r.Run, 1)
	if len(r.Samples) != 1 {
		t.Fatalf("second: %v", seqs(r))
	}
	smp := r.Samples[0]
	// 500 ticks passed: 200 used (user+system), 10 iowait, 20 steal.
	if smp.Start || smp.CPU == nil || *smp.CPU != (CPU{Used: 40, IOWait: 2, Steal: 4}) {
		t.Errorf("cpu = %+v", smp.CPU)
	}
	// sda alone: its partition, LVM volume and loop device repeat the same bytes.
	if smp.Disk == nil || *smp.Disk != (DiskRates{Read: 1 << 20, Write: 3 << 20}) {
		t.Errorf("disk = %+v", smp.Disk)
	}
	if smp.Net == nil || *smp.Net != (NetRates{Receive: 4000, Transmit: 2000}) {
		t.Errorf("net = %+v", smp.Net)
	}

	// Then about every interval: 3 seconds on is too soon, 5 seconds on is due; rates are per
	// second of the time that actually passed.
	h.advance(3 * time.Second)
	if r := s.report(r.Run, 2); len(r.Samples) != 0 {
		t.Fatalf("a sample 3s later: %v", seqs(r))
	}
	h.advance(2 * time.Second)
	h.set(cpuTimes{user: 1150, system: 550, idle: 8270, iowait: 110, steal: 20}, byteCounters{in: 6 << 20, out: 3 << 20}, byteCounters{in: 14000, out: 2000})
	r = s.report(r.Run, 2)
	if len(r.Samples) != 1 || r.Samples[0].Disk.Read != 1<<20 || r.Samples[0].Net.Receive != 2000 {
		t.Fatalf("third: %+v", r.Samples)
	}
	// No CPU time passed at all: no CPU answer rather than a division by zero.
	if r.Samples[0].CPU != nil {
		t.Errorf("cpu with no ticks = %+v", r.Samples[0].CPU)
	}
}

func TestSamplerResetsAndGaps(t *testing.T) {
	h := newFakeHost(t)
	s := h.module().samples
	h.set(cpuTimes{user: 1000, idle: 9000}, byteCounters{in: 10 << 20, out: 10 << 20}, byteCounters{in: 1 << 30, out: 1 << 30})
	run := s.report("", 0).Run

	// The disk was re-created and the interface counters went down: no rate for this
	// interval, rather than a huge or negative one. CPUs went offline: the same for the CPU.
	h.advance(time.Second)
	h.set(cpuTimes{user: 900, idle: 9500}, byteCounters{in: 1 << 20, out: 1 << 20}, byteCounters{in: 100, out: 100})
	smp := s.report(run, 1).Samples[0]
	if smp.Start || smp.Disk != nil || smp.Net != nil || smp.CPU != nil || smp.Memory == nil {
		t.Errorf("after a reset: %+v", smp)
	}
	// The next interval counts again from the new values.
	h.advance(5 * time.Second)
	h.set(cpuTimes{user: 950, idle: 9950}, byteCounters{in: 6 << 20, out: 1 << 20}, byteCounters{in: 600, out: 100})
	smp = s.report(run, 2).Samples[0]
	if smp.Disk == nil || smp.Disk.Read != 1<<20 || smp.Net == nil || smp.Net.Receive != 100 || smp.CPU == nil || smp.CPU.Used != 10 {
		t.Errorf("after the reset: %+v %+v %+v", smp.Disk, smp.Net, smp.CPU)
	}

	// Nobody asked for a minute: the next sample starts a new run instead of averaging the
	// rates over the pause.
	h.advance(time.Minute)
	smp = s.report(run, 3).Samples[0]
	if !smp.Start || smp.Disk != nil || smp.CPU != nil {
		t.Errorf("after a pause: %+v", smp)
	}
}

func TestSamplerHistory(t *testing.T) {
	h := newFakeHost(t)
	s := h.module().samples
	run := s.report("", 0).Run
	for i := 0; i < 400; i++ { // over half an hour, a sample every 5 seconds
		h.advance(5 * time.Second)
		s.report(run, 0)
	}
	if len(s.ring) > s.limit || s.limit != int(15*time.Minute/(4*time.Second))+2 {
		t.Errorf("ring = %d, limit %d", len(s.ring), s.limit)
	}
	// All of the window, in order, and nothing older.
	all := s.report("another run", 395)
	if n := len(all.Samples); n != 181 {
		t.Errorf("window holds %d samples", n)
	}
	from := h.now.Add(-15 * time.Minute).UnixMilli()
	for i, smp := range all.Samples {
		if smp.T < from || (i > 0 && smp.Seq != all.Samples[i-1].Seq+1) {
			t.Fatalf("sample %d: %+v", i, smp)
		}
	}
	// A client of this run gets only what it has not seen.
	if got := seqs(s.report(run, 399)); fmt.Sprint(got) != "[400 401]" {
		t.Errorf("since 399: %v", got)
	}
	// A client of another run (the server restarted) gets everything.
	if got := s.report("old", 400); len(got.Samples) != 181 {
		t.Errorf("another run: %d samples", len(got.Samples))
	}
}

// Clients polling together share one series: the host is read once per interval however
// many ask.
func TestSamplerSharedByClients(t *testing.T) {
	h := newFakeHost(t)
	s := h.module().samples
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); s.report("", 0) }()
	}
	wg.Wait()
	if s.seq != 1 {
		t.Errorf("8 clients at once took %d samples", s.seq)
	}
}

func TestSamplerReportsMissingSources(t *testing.T) {
	h := newFakeHost(t)
	h.sys = filepath.Join(h.sys, "missing")
	h.proc = filepath.Join(t.TempDir(), "proc")
	writeFile(t, filepath.Join(h.proc, "meminfo"), "MemTotal: 100 kB\nMemAvailable: 50 kB\n")
	r := h.module().samples.report("", 0)
	for _, src := range []string{"cpu", "disk", "net", "filesystems"} {
		if r.Errors[src] == "" {
			t.Errorf("no error for %s: %v", src, r.Errors)
		}
	}
	if r.Errors["memory"] != "" || r.Samples[0].Memory == nil || r.Samples[0].Memory.Total != 100<<10 {
		t.Errorf("memory: %v %+v", r.Errors, r.Samples[0].Memory)
	}
	if r.Counted.Disks == nil || len(r.Counted.Disks) != 0 || r.Filesystems == nil || r.Host.Load != nil {
		t.Errorf("empty parts: %+v %+v %+v", r.Counted, r.Filesystems, r.Host)
	}
}

func TestRatesSumOnlyDevicesSeenTwice(t *testing.T) {
	prev := map[string]byteCounters{"sda": {in: 100, out: 100}, "sdb": {in: 500, out: 500}}
	cur := map[string]byteCounters{"sda": {in: 300, out: 200}, "sdb": {in: 10, out: 900}, "sdc": {in: 1 << 30, out: 0}}
	in, out, ok := rates(prev, cur, 2)
	// sdb was reset and sdc is new: only sda counts this interval.
	if !ok || in != 100 || out != 50 {
		t.Errorf("rates = %v %v %v", in, out, ok)
	}
	if _, _, ok := rates(prev, map[string]byteCounters{}, 2); ok {
		t.Error("no devices: a rate")
	}
	if _, _, ok := rates(nil, cur, 2); ok {
		t.Error("no reading before: a rate")
	}
}
