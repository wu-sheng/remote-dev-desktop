# Protect the desktop from accidental signals

This optional configuration matches the desktop VM with UID 1001 and cgroup v2.
The system unit attaches a BPF LSM program at boot. The link pinned at
`/sys/fs/bpf/rdd-signals` keeps it active after the loader exits. The service
should show `active (exited)`.

Under `user@1001.service` the guard covers the user manager in `init.scope`,
direct service units of `rddfront.slice`, and `session.slice/dbus.service`.
It rejects direct signals from ordinary processes outside the target unit.
Signal 0 checks, same-unit signals, the user manager, root and privileged kernel
signals are exempt. The guard prevents accidental cleanup. An agent with the same
account can still use the user bus or sudo. Cgroup writes and OOM kills remain
possible.

The recovery drop-in restarts the user manager three seconds after an unexpected
exit, including a clean exit, with a limit of five starts per minute. Recovery
starts enabled services. In-flight tasks can still be lost.

## Maintenance

Keep the guard enabled during upgrades and reboots. Use the normal installer
or `systemctl --user restart` on the intended service. An explicit systemd stop
or system shutdown suppresses automatic recovery. Restarting the user manager
interrupts running work. Restarting gateways can interrupt transfers or streams.

## Install on a matching VM

Confirm the UID, cgroup layout and kernel support before installing. A different
UID or layout requires updating both the BPF checks and the service dependencies.
The build uses GCC, Clang with the BPF target, Linux UAPI headers and libbpf.
Run these commands from the desktop repository root as the desktop user.

```sh
test "$(id -u)" = 1001
test -r /sys/kernel/btf/vmlinux
sudo grep -w bpf /sys/kernel/security/lsm
findmnt -n -t bpf -M /sys/fs/bpf
systemctl --user show desktop-server aoe-dashboard demo-gateway file-gateway -p ControlGroup
scripts/bounded deploy/signal-guard/build.sh
```

Only install the guard object. The probe object targets a disposable test unit
named `rdd-signal-probe.service` in `rddtests.slice`. It has no production targets.

```sh
src=deploy/signal-guard
dest=/usr/local/libexec/rdd-signal-guard
sudo install -D -m 755 build/signal-guard/attach "$dest/attach"
sudo install -m 644 build/signal-guard/guard.bpf.o "$dest/"
sudo install -m 644 "$src/rdd-signal-guard.service" /etc/systemd/system/
sudo install -D -m 644 "$src/90-desktop-recovery.conf" /etc/systemd/system/user@1001.service.d/90-desktop-recovery.conf
sudo systemctl daemon-reload
sudo systemctl enable --now rdd-signal-guard.service
```

For a subsequent guard update, restart only `rdd-signal-guard.service` to
replace the pinned link. This leaves a brief gap in signal protection.
Recheck after any kernel or cgroup layout change.

```sh
systemctl status rdd-signal-guard.service
sudo stat /sys/fs/bpf/rdd-signals
systemctl show user@1001.service -p Restart -p RestartUSec -p NRestarts
curl -fsS http://127.0.0.1:8090/desk-api/healthz
```

## Rollback

Run `sudo systemctl disable --now rdd-signal-guard.service` to detach the guard.
To undo automatic recovery, remove only the `90-desktop-recovery.conf` drop-in
from `/etc/systemd/system/user@1001.service.d/` and run `sudo systemctl daemon-reload`.
Keep the independent resource protection drop-in in place.
