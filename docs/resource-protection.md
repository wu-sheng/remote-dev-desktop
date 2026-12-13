# Resource protection

`scripts/desktop-resources` writes systemd slices and drop-ins that cap the workloads (agents,
tests and containers) and protect the front services, HAProxy and ssh. The policy reduces contention when the VM is busy. It cannot guarantee uptime. `scripts/docker-resources.py` points Docker's containers at the
workload slice. Both are opt-in and restart nothing.

## Host

- Ubuntu with systemd 259 and the unified cgroup v2 hierarchy mounted with `memory_recursiveprot`
- the `cpu`, `cpuset`, `io`, `memory` and `pids` controllers at the root
- exactly CPUs 0-15 online, with at least 62 GiB of memory
- one workstation user, who runs the script (never root) and has `sudo -n`

The preflight checks the online CPU list, the memory total, the root controllers, that CPU 7's
SMT siblings are `7,15`, that `/sys/fs/cgroup` is mounted with `memory_recursiveprot` (read
from `/proc/self/mountinfo`), and each capped slice's `memory.current` against its MemoryHigh.
Both installation and verification run the same topology and mount checks.

Workloads get CPUs 0-6 and 8-14. CPUs 7 and 15 stay free of workloads. If they are not SMT
siblings, each shares a core with a workload CPU. Without `memory_recursiveprot`, the
MemoryMin values of the parent slices do not pass protection down to the services in them.

## Architecture

```
system.slice           MemoryMin=2560M
├─ haproxy.service     MemoryMin=512M  CPUWeight=1000 IOWeight=1000
└─ ssh.service         MemoryMin=128M  CPUWeight=500  IOWeight=500
rddwork.slice          8G high, 10G max, CPUs 0-6,8-14, weights 50   (Docker, system jobs)
user.slice > user-UID.slice > user@UID.service   MemoryMin=3584M, weights 500, Delegate=cpu cpuset io memory pids
   ├─ rddfront.slice   MemoryMin=3584M CPUWeight=1000 IOWeight=1000
   │    aoe-dashboard, desktop-server, demo-gateway, file-gateway (Slice=rddfront.slice)
   ├─ background.slice 32G high, 36G max, CPUs 0-6,8-14, weights 50  (AoE sessions)
   ├─ app.slice        3G high, 4G max, CPUs 0-6,8-14, weights 50
   └─ rddtests.slice   5G high, 6G max, CPUs 0-6,8-14, weights 50   (scripts/bounded)
```

rddwork.slice and rddfront.slice are new units. The rest are drop-ins named
`80-rdd-resources.conf`. Each of these systemd files starts with a marker, and a file without it
is never touched. Docker's `daemon.json` carries no marker.

**What runs where.** rddfront.slice holds the four front services and the processes they start
for themselves, such as the AoE Channels worker that aoe-dashboard runs and the monitoring that
desktop-server does in its own process. It is never a place for user workloads. AoE's agent
sessions, test jobs and demo backends (the apps agents publish) run in the workload slices,
outside the front.

**The reserved CPUs.** Nothing pins processes to CPUs 7 and 15. They are free of the capped
workloads, and every process outside the workload slices can still use them. That includes
the front services, the cloud guest agent (`guest_agent`), the rest of the OS and an ssh login
used for recovery.

## Budget

| Group | Memory | CPU |
| --- | --- | --- |
| Workload maximums (rddwork 10G, background 36G, app 4G, rddtests 6G) | 56 GiB | 0-6,8-14 |
| Desktop services (3.5 GiB) and HAProxy (512 MiB) | 4 GiB minimum | all, weight 1000 |
| The rest of the OS, ssh included (ssh has a 128 MiB minimum of its own) | 2 GiB | all |
| Total the preflight requires | 62 GiB | 0-15 |

system.slice's 2560M minimum is HAProxy's 512 MiB plus the 2 GiB for the OS.

**What MemoryMin does.** MemoryMin keeps memory a group already uses from being reclaimed while
it stays under its minimum. It allocates nothing in advance, so an idle front uses only what it
needs and the rest is free for others until the front grows into it. It is set along the whole
cgroup path, so the protection reaches the leaf. file-gateway keeps its own `MemoryMax=512M`
from `deploy/file-gateway.service`, and check expects it.

**What the caps do.** The 56 GiB is split into fixed budgets, one per slice. A slice cannot
borrow unused memory from another, so `background.slice` stops at 36G even while `app.slice`
is idle. Past MemoryHigh the kernel throttles and reclaims a slice's memory. If reclaim cannot keep usage below MemoryMax, the kernel may kill a process in that slice.

## Make targets

| Target | Runs |
| --- | --- |
| `make plan-resources` | `python3 scripts/desktop-resources plan` |
| `make install-resources` | `python3 scripts/desktop-resources install` |
| `make check-resources` | `python3 scripts/desktop-resources check` |
| `make remove-resources` | `python3 scripts/desktop-resources remove` |
| `make plan-docker-resources` and the install, check and remove forms | `python3 scripts/docker-resources.py` with the same command |

`scripts/check-boot.sh` runs `desktop-resources check` when the files are installed. Ordinary
deployment (`make install` and the gateways' install targets) does not rewrite these files.

## Deploy

1. Run `make plan-resources`. It prints the preflight (see [Host](#host)), each file with its
   state (new, current, changed, foreign) and the commands install runs.
2. Run `make install-resources`. It repeats the preflight, writes system files with
   `sudo -n install`, runs `sudo systemctl daemon-reload`, and starts rddwork.slice. On the
   first install it runs `systemctl --user daemon-reexec`, so the user manager's slices pick
   up the newly delegated `cpuset` and `io`. When the files are already current and the
   controllers already delegated, it runs `systemctl --user daemon-reload` instead.
3. Move the four front services by restarting them one at a time, in the order install prints.
   - `file-gateway.service` cuts off transfers in progress. Check the File Transfers panel shows none active.
   - `demo-gateway.service` unpublishes every demo. Check Published Sites first and republish after.
   - `desktop-server.service` returns quickly, and HAProxy serves the plain dashboard meanwhile.
   - `aoe-dashboard.service` goes last. With AoE Channels, confirm the channels worker reconnects (see [aoe-channels.md](aoe-channels.md#verify)).
4. Run `make check-resources`.

## Check

The audit exits with status 1 when it detects drift. It compares the files with the plan and reads the kernel's
`memory.min`, `memory.high`, `memory.max`, `cpu.weight`, `io.weight` and
`cpuset.cpus.effective` for each unit. It confirms delegated controllers, that rddfront.slice,
its ancestors and HAProxy have no memory cap and all CPUs, and that each front service runs in
rddfront.slice. AoE session scopes must sit in background.slice (`--session-slice` changes it)
or rddtests.slice. Docker scopes must sit under rddwork.slice (`--no-docker` skips that). The audit
omits AoE session identifiers. It also verifies CPU 7's SMT siblings
and the `memory_recursiveprot` mount option.

## Launching work

```sh
systemd-run --user --slice=background.slice --scope -- make test          # a task
systemd-run --user --slice=app.slice --unit=my-app -- ./serve --port 3000 # a service or demo backend
sudo systemd-run --slice=rddwork.slice --unit=batch-job -- /usr/local/bin/job
scripts/bounded go test ./...                                             # rddtests.slice
```

## Docker

Docker must use the systemd cgroup driver, the default on cgroup v2. Plan maintenance for a
time with no active containers. `make install-docker-resources` needs rddwork.slice installed
first. It merges `"cgroup-parent": "rddwork.slice"` into `/etc/docker/daemon.json`, keeping
the other keys, mode and owner, validates the candidate with `dockerd --validate` and replaces
the file atomically. It refuses a file with another cgroup parent, duplicate keys or invalid
JSON, prints no config values and never restarts dockerd. Apply it with
`sudo systemctl restart docker`, then run a local smoke probe.

The probe needs the `busybox:1.36` image already on the machine, since `--pull=never` keeps it
from downloading anything. It runs in a private cgroup namespace and is inspected from the
host. Cleanup targets only the test container.

```sh
id=$(docker run -d --rm --pull=never --read-only --network=none --memory 64m \
  --cgroupns=private busybox:1.36 sleep 30) || exit 1
trap 'docker rm -f "$id" >/dev/null 2>&1' EXIT
pid=$(docker inspect -f '{{.State.Pid}}' "$id")
cat "/proc/$pid/cgroup"                           # expect 0::/rddwork.slice/docker-<id>.scope
make check-docker-resources
```

**Never share the host's cgroup namespace** (`--cgroupns=host`) in a probe. On this VM it left
the host's cgroup2 mount without `memory_recursiveprot`, `nsdelegate` and
`memory_hugetlb_accounting`. Inspect the mount options if the audit reports drift.

```sh
grep ' /sys/fs/cgroup ' /proc/self/mountinfo
```

`make check-resources` also fails without `memory_recursiveprot`. The following command restored the original options on the remotedev.ws VM. Verify the original mount options before using it anywhere else.

```sh
sudo mount -t cgroup2 -o remount,rw,nosuid,nodev,noexec,relatime,nsdelegate,memory_recursiveprot,memory_hugetlb_accounting cgroup2 /sys/fs/cgroup
```

With `live-restore` enabled, a running container may remain in its original system.slice scope. An
operator may split the 10G pool by hand while it runs, giving that container 2G max, 1536M high,
weights 50 and CPUs 0-6,8-14 at runtime, and rddwork.slice 8G max and 6656M high. The audit
recognises this split and warns. Once that container exits, check prints the restore command
`sudo systemctl set-property --runtime rddwork.slice MemoryHigh=8G MemoryMax=10G`.

## Caveats

- Only processes systemd places in these slices are capped. SSH logins land in `session-N.scope`
  under user-UID.slice, outside the workload slices. Jobs in custom slices, cgroups made by other
  tools and units with their own overrides elsewhere are also unmanaged.
- IO weights take effect only where the kernel and the disk's scheduler support weighting (BFQ
  or `io.cost`). Elsewhere `io.weight` is set and has no effect.

## Rollback and recovery

1. Run `make remove-docker-resources`. It deletes the key only when it is `rddwork.slice`. Then
   restart dockerd with `sudo systemctl restart docker`, so new containers leave rddwork.slice.
2. Move every application service out of rddwork.slice, by stopping it or restarting it in
   another slice. `make remove-resources` refuses while rddwork.slice has processes.
3. Run `make remove-resources`. It deletes only marked systemd files, reloads both managers and
   restarts nothing.
4. Restart the front services one at a time, with the same checks as in [Deploy](#deploy), to
   move them out of rddfront.slice. An empty rddwork.slice stays until reboot.

If the desktop stops answering, connect over ssh, which keeps its own protection and can use
the reserved CPUs, run `make check-resources`, and roll back from there.
