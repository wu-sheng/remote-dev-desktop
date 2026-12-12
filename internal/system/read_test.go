package system

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseStat(t *testing.T) {
	data := "cpu  100 5 50 1000 20 3 7 9 40 0\ncpu0 50 2 25 500 10 1 3 4 20 0\ncpu1 50 3 25 500 10 2 4 5 20 0\nintr 12345 0\nctxt 99\n"
	got, cpus, err := parseStat([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	want := cpuTimes{user: 100, nice: 5, system: 50, idle: 1000, iowait: 20, irq: 3, softirq: 7, steal: 9}
	if got != want || cpus != 2 {
		t.Errorf("got %+v, %d cpus", got, cpus)
	}
	// Guest time is already in user and nice: the total leaves it out.
	if got.total() != 1194 {
		t.Errorf("total = %d", got.total())
	}
	// An old kernel's shorter line: the missing columns are zero.
	old, _, err := parseStat([]byte("cpu 1 2 3 4\n"))
	if err != nil || old != (cpuTimes{user: 1, nice: 2, system: 3, idle: 4}) {
		t.Errorf("old line: %+v, %v", old, err)
	}
	for _, bad := range []string{"", "intr 1\n", "cpu 1 2\n", "cpu 1 2 x 4\n"} {
		if _, _, err := parseStat([]byte(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestParseMeminfo(t *testing.T) {
	m, err := parseMeminfo([]byte("MemTotal:       1000 kB\nMemFree:         100 kB\nMemAvailable:    600 kB\nBuffers:          50 kB\nCached:          200 kB\nSwapTotal:       400 kB\nSwapFree:        300 kB\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Memory{Total: 1000 << 10, Available: 600 << 10, Used: 400 << 10, SwapTotal: 400 << 10, SwapUsed: 100 << 10}); m != want {
		t.Errorf("got %+v", m)
	}
	// Before MemAvailable (Linux 3.14): free memory, buffers and page cache.
	m, err = parseMeminfo([]byte("MemTotal: 1000 kB\nMemFree: 100 kB\nBuffers: 50 kB\nCached: 200 kB\n"))
	if err != nil || m.Available != 350<<10 || m.Used != 650<<10 || m.SwapTotal != 0 {
		t.Errorf("estimated: %+v, %v", m, err)
	}
	if _, err := parseMeminfo([]byte("MemFree: 1 kB\n")); err == nil {
		t.Error("no MemTotal: no error")
	}
}

func TestParseDiskstats(t *testing.T) {
	data := "   8       0 sda 4011131 461664 1000 2771558 10891423 16683818 3000 46857970 0 5666844 50571221\n" +
		"   8       1 sda1 4009968 460669 900 2771015 10891138 16683748 2900 46857532 0 6118173 50274136\n" +
		" 253       0 dm-0 1 0 2 0 1 0 2 0 0 0 0\n   7 0 loop0 short\n"
	got, err := parseDiskstats([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]byteCounters{"sda": {in: 1000 * 512, out: 3000 * 512}, "sda1": {in: 900 * 512, out: 2900 * 512}, "dm-0": {in: 1024, out: 1024}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestParseNetDev(t *testing.T) {
	data := "Inter-|   Receive                                                |  Transmit\n" +
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n" +
		"    lo: 10619742978 8991635    0    0    0     0          0         0 10619742978 8991635    0    0    0     0       0          0\n" +
		"  ens4:92232553365 8726384    0    0    0     0          0         0 4199896313 5556041    0    0    0     0       0          0\n" +
		"docker0: 1 2 3\n"
	got, err := parseNetDev([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]byteCounters{"lo": {in: 10619742978, out: 10619742978}, "ens4": {in: 92232553365, out: 4199896313}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

func symlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPhysicalDisks(t *testing.T) {
	sys := t.TempDir()
	for name, target := range map[string]string{
		"sda":     "../devices/pci0000:00/0000:00:03.0/virtio0/host0/target0:0:1/0:0:1:0/block/sda",
		"nvme1n1": "../devices/pci0000:00/0000:00:04.0/nvme/nvme1/nvme1n1",
		"nvme0n1": "../devices/virtual/nvme-subsystem/nvme-subsys0/nvme0n1", // a multipath head
		"dm-0":    "../devices/virtual/block/dm-0",
		"md0":     "../devices/virtual/block/md0",
		"loop0":   "../devices/virtual/block/loop0",
		"zram0":   "../devices/virtual/block/zram0",
	} {
		symlink(t, target, filepath.Join(sys, "block", name))
	}
	got, err := physicalDisks(sys)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{"sda": true, "nvme1n1": true, "nvme0n1": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	if _, err := physicalDisks(filepath.Join(sys, "none")); err == nil {
		t.Error("no /sys/block: no error")
	}
}

func TestPhysicalInterfaces(t *testing.T) {
	sys := t.TempDir()
	net := filepath.Join(sys, "class", "net")
	symlink(t, "../../../virtio1", filepath.Join(net, "ens4", "device"))
	writeFile(t, filepath.Join(net, "lo", "type"), "772\n")
	writeFile(t, filepath.Join(net, "docker0", "bridge", "bridge_id"), "8000.0242\n")
	writeFile(t, filepath.Join(net, "veth43a1d2c", "type"), "1\n")
	writeFile(t, filepath.Join(net, "wg0", "type"), "65534\n")
	got, err := physicalInterfaces(sys)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{"ens4": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}

	// Inside a container no interface has a device: all but loopback and bridges count.
	if err := os.RemoveAll(filepath.Join(net, "ens4")); err != nil {
		t.Fatal(err)
	}
	got, _ = physicalInterfaces(sys)
	if want := map[string]bool{"veth43a1d2c": true, "wg0": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("fallback: got %v", got)
	}
}

const mountinfo = `27 1 8:1 / / rw,relatime shared:1 - ext4 /dev/root rw,discard
28 27 0:7 / /dev rw,nosuid shared:2 - devtmpfs devtmpfs rw
34 27 0:28 / /run rw,nosuid,nodev shared:12 - tmpfs tmpfs rw
40 27 8:13 / /boot rw,relatime shared:20 - ext4 /dev/sda13 rw
41 40 8:15 / /boot/efi rw,relatime shared:21 - vfat /dev/sda15 rw
50 27 7:0 / /snap/core24/2307 ro,nodev,relatime shared:30 - squashfs /dev/loop0 ro
60 27 0:50 / /var/lib/docker/rootfs/overlayfs/514c rw,relatime - overlay overlay rw,lowerdir=/a,upperdir=/b
61 27 8:1 /home/me/src /srv/src\040code rw,relatime - ext4 /dev/root rw
70 27 0:40 /@data /data rw,relatime - btrfs /dev/sdb1 rw,subvol=/@data
71 70 0:41 /@home /data/home rw,relatime - btrfs /dev/sdb1 rw,subvol=/@home
72 27 0:60 / /mnt/nas rw,relatime - nfs4 nas:/export rw
73 27 0:61 / /tank/home rw - zfs tank/home rw
74 27 8:33 / /mnt/my\040disk rw,relatime - ext4 /dev/sdc1 rw
`

func TestParseMountinfo(t *testing.T) {
	var got []string
	for _, m := range parseMountinfo([]byte(mountinfo)) {
		got = append(got, m.point+" "+m.fstype+" "+m.source)
	}
	// One mount per filesystem (the bind mount of / and the second btrfs subvolume are the
	// same filesystems), disk filesystems only, mount points unescaped.
	want := []string{"/ ext4 /dev/root", "/boot ext4 /dev/sda13", "/boot/efi vfat /dev/sda15", "/data btrfs /dev/sdb1",
		"/mnt/my disk ext4 /dev/sdc1", "/tank/home zfs tank/home"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if got := unescapeMount(`a\040b\134c\`); got != `a b\c\` {
		t.Errorf("unescape = %q", got)
	}
}

func TestReadFilesystems(t *testing.T) {
	proc := t.TempDir()
	writeFile(t, filepath.Join(proc, "self", "mountinfo"), mountinfo)
	space := map[string]fsSpace{
		"/":     {size: 1000, free: 300, avail: 250},
		"/boot": {size: 100, free: 90, avail: 85},
		"/data": {size: 0}, // nothing to show
	}
	got, err := readFilesystems(proc, func(p string) (fsSpace, error) {
		if sp, ok := space[p]; ok {
			return sp, nil
		}
		return fsSpace{}, errors.New("permission denied")
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Filesystem{
		{Mount: "/", Type: "ext4", Source: "/dev/root", Size: 1000, Used: 700, Free: 250},
		{Mount: "/boot", Type: "ext4", Source: "/dev/sda13", Size: 100, Used: 10, Free: 85},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	// df's Use%: used over used plus what a user may still write.
	if p := got[0].usedPercent(); p < 73.68 || p > 73.69 {
		t.Errorf("used percent = %v", p)
	}
	if _, err := readFilesystems(t.TempDir(), nil); err == nil {
		t.Error("no mountinfo: no error")
	}
}

func TestParseLoadavgAndUptime(t *testing.T) {
	load, err := parseLoadavg([]byte("2.46 1.28 1.04 2/2557 3894266\n"))
	if err != nil || !reflect.DeepEqual(load, []float64{2.46, 1.28, 1.04}) {
		t.Errorf("load = %v, %v", load, err)
	}
	if _, err := parseLoadavg([]byte("1 2")); err == nil {
		t.Error("short loadavg: no error")
	}
	up, err := parseUptime([]byte("164368.12 2500000.50\n"))
	if err != nil || up != 164368.12 {
		t.Errorf("uptime = %v, %v", up, err)
	}
}
