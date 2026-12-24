# Resource protection

`scripts/desktop-resources` writes systemd slices and drop-ins that protect the front services,
HAProxy and ssh, and give the workloads (agents, tests and containers) ceilings that share the rest
of the machine. The policy reduces contention when the VM is busy. It cannot guarantee uptime. `scripts/docker-resources.py` points Docker's containers at the
workload slice. Both are opt-in and restart nothing.

## Host

- Ubuntu with systemd 259 and the unified cgroup v2 hierarchy mounted with `memory_recursiveprot`
- the `cpu`, `cpuset`, `io`, `memory` and `pids` controllers at the root
- exactly CPUs 0-31 online, with at least 98 GiB of memory (the largest workload ceiling plus
  the protected memory) on the 125.8 GiB VM
- `systemd-oomd` installed and active (`sudo apt install systemd-oomd`), and the kernel's memory
  pressure information in `/proc/pressure/memory`
- one workstation user, who runs the script (never root) and has `sudo -n`

The preflight checks the online CPU list, the memory total, the root controllers, that the reserved SMT
pair is `15,31`, that `/sys/fs/cgroup` is mounted with `memory_recursiveprot` (read
from `/proc/self/mountinfo`), that `systemd-oomd.service` is active and `/proc/pressure/memory`
exists, and each capped slice's `memory.current` against its MemoryHigh.
Both installation and verification run the same topology and mount checks.

Workloads get CPUs 0-14 and 16-30. CPUs 15 and 31 form one complete core
that stays free of capped workloads. Without `memory_recursiveprot`, the
MemoryMin values of the parent slices do not pass protection down to the services in them.

## Architecture

```
system.slice           MemoryMin=3G
├─ haproxy.service     MemoryMin=1G  CPUWeight=1000 IOWeight=1000 OOMScoreAdjust=-900
└─ ssh.service         MemoryMin=256M  CPUWeight=500  IOWeight=500
rddwork.slice          84G high, 90G max, CPUs 0-14,16-30, weights 50, oomd   (Docker, kind, system jobs)
user.slice > user-UID.slice > user@UID.service   MemoryMin=5G, weights 500, Delegate=cpu cpuset io memory pids,
   │                                             ManagedOOMMemoryPressure=auto
   ├─ rddfront.slice   MemoryMin=5G CPUWeight=1000 IOWeight=1000
   │    aoe-dashboard, desktop-server, demo-gateway, file-gateway (Slice=rddfront.slice, OOMScoreAdjust=100)
   ├─ background.slice 64G high, 72G max, CPUs 0-14,16-30, weights 50, oomd  (AoE sessions)
   ├─ app.slice        12G high, 16G max, CPUs 0-14,16-30, weights 50          (AoE's tmux servers, demo backends)
   └─ rddtests.slice   10G high, 12G max, CPUs 0-14,16-30, weights 50, oomd    (scripts/bounded)
tmp.mount              Options=...,size=8G,...   (/tmp, a tmpfs)
```

"oomd" is `ManagedOOMMemoryPressure=kill`; see [Out of memory](#out-of-memory).

rddwork.slice and rddfront.slice are new units. The rest are drop-ins named
`80-rdd-resources.conf`. Each of these systemd files starts with a marker, and a file without it
is never touched. Docker's `daemon.json` carries no marker.

**What runs where.** rddfront.slice holds the four front services and the processes they start
for themselves, such as the AoE Channels worker that aoe-dashboard runs, the monitoring that
desktop-server does in its own process, and its short agent CLI runs: plan limits, and at most
three isolated Memory questions at a time. It is never a place for user workloads. The workloads
run outside the front:

- rddwork.slice: every Docker container (e2e cases, kind nodes) and jobs started with
  `sudo systemd-run --slice=rddwork.slice`
- background.slice: each AoE agent session and everything it runs (shell commands, builds,
  reviews), and the files it leaves in /tmp
- app.slice: AoE's tmux servers, which the sessions' terminals attach to, and demo backends
  (the apps agents publish)
- rddtests.slice: `scripts/bounded` test runs

**The reserved CPUs.** Nothing pins processes to CPUs 15 and 31. They are free of the capped
workloads, and every process outside the workload slices can still use them. That includes
the front services, the cloud guest agent (`guest_agent`), the rest of the OS and an ssh login
used for recovery.

## Budget

| Group | Memory | CPU |
| --- | --- | --- |
| Desktop services (rddfront.slice) | 5 GiB minimum | all, weight 1000 |
| OS including HAProxy (1 GiB) and ssh (256 MiB) | 3 GiB minimum | all |
| Workloads, shared | 117.8 GiB on the 125.8 GiB VM after protection | 0-14,16-30, weight 50 |
| Workload ceilings (Docker 90G, background 72G, app 16G, tests 12G) | 190 GiB combined | |

The preflight requires enough RAM for the largest ceiling plus protected memory
(90 + 5 + 3 = 98 GiB). Docker shares its ceiling with kind and any other jobs in
`rddwork.slice`. The kernel starts reclaiming memory in that slice at 84 GiB.

**What MemoryMin does.** MemoryMin keeps memory a group already uses from being reclaimed while
it stays under its minimum. It allocates nothing in advance, so an idle front uses only what it
needs and the rest is free for others until the front grows into it. It is set along the whole
cgroup path, so the protection reaches the leaf. file-gateway keeps its own `MemoryMax=512M`
from `deploy/file-gateway.service`, and check expects it.

**What the ceilings do.** Each workload slice has its own ceiling and the ceilings overlap: a
slice uses what the others leave, so Docker can run kind clusters while the agents are quiet,
and the agents can build while Docker is idle. Past MemoryHigh the kernel throttles and reclaims
a slice's memory. If reclaim cannot keep usage below MemoryMax, the kernel may kill a process in
that slice. When the workloads together fill the memory they share, systemd-oomd decides
([Out of memory](#out-of-memory)).

## Out of memory

The workload ceilings add up to more than the memory the workloads share, so the slices can
together run the machine short. systemd-oomd watches the memory pressure of rddwork.slice,
background.slice and rddtests.slice (`ManagedOOMMemoryPressure=kill`). When one stays above the
limit (60%, Ubuntu's default) for 20 seconds, it kills the descendant cgroup that reclaims the
most: one container, one AoE session or one test run. It never acts on the front:

- Ubuntu's `systemd-oomd` package sets `ManagedOOMMemoryPressure=kill` on `user@.service`, which
  would make every user unit a candidate, aoe-dashboard and desktop-server included. The
  user@UID.service drop-in sets it back to `auto`, and check verifies what the managers loaded.
- app.slice is not watched: its tmux servers hold every session's terminal. Its own 16G ceiling
  bounds it.

If memory runs out before oomd acts, the kernel's OOM killer picks by size and OOM score.
HAProxy gets `OOMScoreAdjust=-900` and sshd already runs at -1000. A unit of the user manager
cannot go below the manager's own 100, so the front services get 100 instead of the default 200,
which still leaves them above Docker's containers (0). Install also sets the scores of the
running processes with `choom`, so nothing has to restart.

## /tmp

Ubuntu mounts /tmp as a tmpfs of half the memory. Its files hold memory until they are deleted,
count against the slice of whoever wrote them, and cannot be swapped out without swap. The
`tmp.mount` drop-in keeps Ubuntu's options and sets `size=8G`. A daemon reload does not remount
/tmp, so the size applies at the next boot, or at once with `sudo mount -o remount,size=8G /tmp`
when /tmp holds less than 8G.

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

1. Install and start systemd-oomd: `sudo apt install systemd-oomd`. Its package watches every
   user unit until step 3 installs the user@UID.service drop-in, so run step 3 right after.
2. Run `make install-test-slice` to update the shared test limit, then `make plan-resources`.
   The plan shows the [preflight checks](#host), the state of each file (new, current, changed,
   foreign) and the commands that installation runs.
3. Run `make install-resources`. It repeats the preflight, writes system files with
   `sudo -n install`, runs `sudo systemctl daemon-reload`, and starts rddwork.slice. On the
   first install it runs `systemctl --user daemon-reexec`, so the user manager's slices pick
   up the newly delegated `cpuset` and `io`. When the files are already current and the
   controllers already delegated, it runs `systemctl --user daemon-reload` instead. Last, it
   sets the OOM scores of the running HAProxy and front processes.
4. If `systemctl set-property --runtime` changed rddwork.slice, its runtime drop-ins win over the
   unit file until reboot; drop them with `sudo systemctl revert rddwork.slice`, which keeps
   `/etc/systemd/system/rddwork.slice`.
5. Restart only front services that install lists for a move to `rddfront.slice`, one at a time.
   Updating limits on existing slices requires no service or container restart.
   - `file-gateway.service` cuts off transfers in progress. Check the File Transfers panel shows none active.
   - `demo-gateway.service` ends visitor connections. Check Published Sites before and after the restart. Migrate sites first if upgrading an in-memory gateway.
   - `desktop-server.service` returns quickly, and HAProxy serves the plain dashboard meanwhile.
   - `aoe-dashboard.service` goes last. With AoE Channels, confirm the channels worker reconnects (see [aoe-channels.md](aoe-channels.md#verify)).
6. Run `make check-resources`.

## Check

The audit exits with status 1 when it detects drift. It compares the files with the plan and reads the kernel's
`memory.min`, `memory.high`, `memory.max`, `cpu.weight`, `io.weight` and
`cpuset.cpus.effective` for each unit. It confirms delegated controllers, that rddfront.slice,
its ancestors and HAProxy have no memory cap and all CPUs, and that each front service runs in
rddfront.slice. AoE session scopes must sit in background.slice (`--session-slice` changes it)
or rddtests.slice. Docker scopes must sit under rddwork.slice (`--no-docker` skips that). The audit
omits AoE session identifiers. It also verifies the reserved SMT pair
and the `memory_recursiveprot` mount option. Under Memory it compares the
`ManagedOOMMemoryPressure` each manager loaded (`systemctl show`) with the plan and /tmp's tmpfs
size with 8G. It reads the `oom_score_adj` of the HAProxy and front processes.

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
operator may split the 90G pool by hand while it runs, giving that container 2G max, 1536M high,
weights 50 and CPUs 0-14,16-30 at runtime, and rddwork.slice 88G max and 84480M high. The audit
recognises this split and warns. Once that container exits, check prints the restore command,
`sudo systemctl set-property --runtime rddwork.slice` with the plan's MemoryHigh and MemoryMax.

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
