package system

// Reading the host's numbers from procfs and sysfs. Each reader takes the root of procfs or
// sysfs, so tests can point it at a made-up tree, and each parser takes a file's bytes.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// cpuTimes is the first line of /proc/stat: the time all CPUs together spent in each state
// since boot, in clock ticks. The guest columns are left out, as the kernel already counts
// guest time in user and nice.
type cpuTimes struct {
	user, nice, system, idle, iowait, irq, softirq, steal uint64
}

func (c cpuTimes) total() uint64 {
	return c.user + c.nice + c.system + c.idle + c.iowait + c.irq + c.softirq + c.steal
}

// parseStat reads the aggregate CPU line of /proc/stat and counts the per-CPU lines (the
// online CPUs).
func parseStat(data []byte) (cpuTimes, int, error) {
	var t cpuTimes
	found, cpus := false, 0
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 || !strings.HasPrefix(f[0], "cpu") {
			continue
		}
		if f[0] != "cpu" {
			cpus++
			continue
		}
		if len(f) < 5 {
			return t, 0, errors.New("/proc/stat: short cpu line")
		}
		// Older kernels have fewer columns; the missing ones stay zero.
		cols := []*uint64{&t.user, &t.nice, &t.system, &t.idle, &t.iowait, &t.irq, &t.softirq, &t.steal}
		for i, p := range cols {
			if i+1 >= len(f) {
				break
			}
			v, err := strconv.ParseUint(f[i+1], 10, 64)
			if err != nil {
				return t, 0, fmt.Errorf("/proc/stat: %w", err)
			}
			*p = v
		}
		found = true
	}
	if !found {
		return t, 0, errors.New("/proc/stat: no cpu line")
	}
	return t, cpus, nil
}

// Memory is the RAM and swap in bytes. Used is what is not available (MemTotal minus
// MemAvailable): the kernel's own estimate of what can be given to programs without
// swapping, page cache it can drop included.
type Memory struct {
	Total     uint64 `json:"total"`
	Available uint64 `json:"available"`
	Used      uint64 `json:"used"`
	SwapTotal uint64 `json:"swap_total"`
	SwapUsed  uint64 `json:"swap_used"`
}

// parseMeminfo reads /proc/meminfo. Kernels before 3.14 have no MemAvailable; there it is
// estimated as free memory plus buffers and page cache.
func parseMeminfo(data []byte) (Memory, error) {
	kb := map[string]uint64{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		if v, err := strconv.ParseUint(f[0], 10, 64); err == nil {
			kb[name] = v
		}
	}
	total, ok := kb["MemTotal"]
	if !ok || total == 0 {
		return Memory{}, errors.New("/proc/meminfo: no MemTotal")
	}
	avail, ok := kb["MemAvailable"]
	if !ok {
		avail = kb["MemFree"] + kb["Buffers"] + kb["Cached"]
	}
	avail = min(avail, total)
	m := Memory{Total: total * 1024, Available: avail * 1024, Used: (total - avail) * 1024, SwapTotal: kb["SwapTotal"] * 1024}
	if free := kb["SwapFree"]; free <= kb["SwapTotal"] {
		m.SwapUsed = (kb["SwapTotal"] - free) * 1024
	}
	return m, nil
}

// byteCounters are a device's cumulative bytes: read and written for a disk, received and
// transmitted for a network interface.
type byteCounters struct {
	in, out uint64
}

// sectorBytes is the unit of /proc/diskstats' sector counts, whatever the disk's own sector
// size is.
const sectorBytes = 512

// parseDiskstats reads /proc/diskstats: bytes read and written per block device, partitions
// and stacked devices included (the caller picks the ones to count).
func parseDiskstats(data []byte) (map[string]byteCounters, error) {
	out := map[string]byteCounters{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 {
			continue
		}
		read, err1 := strconv.ParseUint(f[5], 10, 64)
		written, err2 := strconv.ParseUint(f[9], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		out[f[2]] = byteCounters{in: read * sectorBytes, out: written * sectorBytes}
	}
	return out, sc.Err()
}

// parseNetDev reads /proc/net/dev: bytes received and transmitted per network interface.
func parseNetDev(data []byte) (map[string]byteCounters, error) {
	out := map[string]byteCounters{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		// An interface name cannot hold a colon; the header lines have none before their "|".
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok || strings.Contains(name, "|") {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		rx, err1 := strconv.ParseUint(f[0], 10, 64)
		tx, err2 := strconv.ParseUint(f[8], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		out[strings.TrimSpace(name)] = byteCounters{in: rx, out: tx}
	}
	return out, sc.Err()
}

// physicalDisks names the block devices whose I/O counts, so that one read is counted once:
// whole disks (the entries of /sys/block; partitions sit inside them) that are not virtual.
// Device-mapper (LVM, dm-crypt), software RAID, loop, ram, zram, nbd and rbd devices live
// under /sys/devices/virtual and are left out: their I/O reaches a physical disk (or the
// network) and counts there. A native NVMe multipath head is virtual too, but its paths are
// hidden from /proc/diskstats, so it is counted.
func physicalDisks(sys string) (map[string]bool, error) {
	dir := filepath.Join(sys, "block")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if !strings.Contains(target, "/devices/virtual/") || strings.HasPrefix(e.Name(), "nvme") {
			out[e.Name()] = true
		}
	}
	return out, nil
}

// physicalInterfaces names the network interfaces whose traffic counts: those backed by a
// device (/sys/class/net/<name>/device), such as a NIC or a VM's virtio or ENA interface.
// Loopback, bridges (docker0), veth pairs, tunnels, VLANs and bonds have no device: their
// traffic is local or also crosses a physical interface, where it counts once. Where no
// interface has a device (inside a container), every interface but loopback and bridges
// counts.
func physicalInterfaces(sys string) (map[string]bool, error) {
	dir := filepath.Join(sys, "class", "net")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out, fallback := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if _, err := os.Lstat(filepath.Join(dir, name, "device")); err == nil {
			out[name] = true
			continue
		}
		if name == "lo" || readTrim(filepath.Join(dir, name, "type")) == "772" { // ARPHRD_LOOPBACK
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, name, "bridge")); err == nil {
			continue
		}
		fallback[name] = true
	}
	if len(out) == 0 {
		return fallback, nil
	}
	return out, nil
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Filesystem is one disk filesystem and its space in bytes. Free is what an unprivileged
// user can still write (df's "Avail"); Used is the blocks in use. Size also holds the
// blocks reserved for root, so Used and Free need not add up to it.
type Filesystem struct {
	Mount  string `json:"mount"`
	Type   string `json:"type"`
	Source string `json:"source"`
	Size   uint64 `json:"size"`
	Used   uint64 `json:"used"`
	Free   uint64 `json:"free"`
}

// usedPercent is df's "Use%": used blocks over what an unprivileged user could have.
func (f Filesystem) usedPercent() float64 {
	if f.Used+f.Free == 0 {
		return 0
	}
	return float64(f.Used) / float64(f.Used+f.Free) * 100
}

// diskTypes are the filesystem types that hold their data on a disk. Memory-backed (tmpfs),
// virtual (proc, overlay, cgroup), network (nfs, cifs, fuse) and read-only image (squashfs:
// snaps, always full) filesystems are left out, so statfs never waits on a network server.
var diskTypes = map[string]bool{
	"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "bcachefs": true, "f2fs": true,
	"jfs": true, "reiserfs": true, "nilfs2": true, "zfs": true, "vfat": true, "exfat": true, "ntfs": true,
	"ntfs3": true, "hfsplus": true,
}

// maxFilesystems bounds the list, on hosts with many disks.
const maxFilesystems = 24

// mount is one line of /proc/self/mountinfo, the parts used here.
type mount struct {
	dev, point, fstype, source string
}

// parseMountinfo reads /proc/self/mountinfo and keeps one mount of each disk filesystem:
// a filesystem mounted at several places (bind mounts, btrfs subvolumes) shares its space,
// so it is listed once, at its shortest mount point.
func parseMountinfo(data []byte) []mount {
	best := map[string]mount{}
	var order []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		left, right, ok := strings.Cut(sc.Text(), " - ")
		if !ok {
			continue
		}
		l, r := strings.Fields(left), strings.Fields(right)
		if len(l) < 5 || len(r) < 2 {
			continue
		}
		m := mount{dev: l[2], point: unescapeMount(l[4]), fstype: r[0], source: unescapeMount(r[1])}
		if !diskTypes[m.fstype] || (m.fstype != "zfs" && !strings.HasPrefix(m.source, "/dev/")) {
			continue
		}
		key := m.dev
		if m.fstype == "btrfs" { // subvolumes get device numbers of their own
			key = "btrfs " + m.source
		}
		old, seen := best[key]
		if !seen {
			order = append(order, key)
		}
		if !seen || len(m.point) < len(old.point) {
			best[key] = m
		}
	}
	out := make([]mount, 0, len(order))
	for _, k := range order {
		out = append(out, best[k])
	}
	sort.Slice(out, func(i, j int) bool { return out[i].point < out[j].point })
	return out
}

// unescapeMount undoes mountinfo's octal escapes (\040 for a space, \011, \012, \134).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// fsSpace is what statfs says about a mounted filesystem, in bytes.
type fsSpace struct {
	size, free, avail uint64
}

// readFilesystems lists the disk filesystems and their space. A mount point that cannot be
// examined (no permission on its directory) is left out.
func readFilesystems(proc string, statfs func(string) (fsSpace, error)) ([]Filesystem, error) {
	data, err := os.ReadFile(filepath.Join(proc, "self", "mountinfo"))
	if err != nil {
		return nil, err
	}
	out := []Filesystem{}
	for _, m := range parseMountinfo(data) {
		if len(out) == maxFilesystems {
			break
		}
		sp, err := statfs(m.point)
		if err != nil || sp.size == 0 {
			continue
		}
		out = append(out, Filesystem{Mount: m.point, Type: m.fstype, Source: m.source,
			Size: sp.size, Used: sp.size - min(sp.free, sp.size), Free: sp.avail})
	}
	return out, nil
}

// parseLoadavg reads the 1, 5 and 15 minute load averages from /proc/loadavg.
func parseLoadavg(data []byte) ([]float64, error) {
	f := strings.Fields(string(data))
	if len(f) < 3 {
		return nil, errors.New("/proc/loadavg: short")
	}
	out := make([]float64, 3)
	for i := range out {
		v, err := strconv.ParseFloat(f[i], 64)
		if err != nil {
			return nil, fmt.Errorf("/proc/loadavg: %w", err)
		}
		out[i] = v
	}
	return out, nil
}

// parseUptime reads the seconds since boot from /proc/uptime.
func parseUptime(data []byte) (float64, error) {
	f := strings.Fields(string(data))
	if len(f) == 0 {
		return 0, errors.New("/proc/uptime: empty")
	}
	return strconv.ParseFloat(f[0], 64)
}
