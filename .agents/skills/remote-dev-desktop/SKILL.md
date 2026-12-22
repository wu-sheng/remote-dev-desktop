---
name: remote-dev-desktop
description: Install, deploy, and test the Remote Dev Desktop repository. Use for desktop-server, its web UI, the opt-in demo gateway behind Published Sites, the opt-in file gateway behind file transfers, HAProxy integration, the agents' MCP tools (code_view_link, the demo tools and the file transfer tools), and resource-bounded verification on the shared development VM.
---

# Remote Dev Desktop

Run commands from the checkout being worked on. On the shared VM, agents and worktrees use the same Unix account. Each verification job gets up to **2 GiB**. All jobs started through the runner share **6 GiB** in the account’s `rddtests.slice`. A nested runner reuses the current job. The production services run separately.

## Set up and deploy

1. Install the Go version specified in `go.mod`, Node.js 18 or later, and Python 3 for the full suite. The Makefile also finds Go at `/usr/local/go/bin/go`. The VM uses systemd with a user manager and cgroup v2 memory controls.
2. Run `make install-test-slice` once as the workstation user on a new desktop VM. The target installs the persistent slice and verifies a job can run under its limits. Use `systemctl --user show rddtests.slice -p MemoryMax` to check the shared ceiling. On a machine with neither the slice nor the desktop service installed, the runner executes commands normally.
3. For an authorized release, verify the intended checkout, then use `make install` for the embedded UI and desktop-server. This restarts the user service on loopback port 8090 and never touches the demo gateway. Check `curl -fsS http://127.0.0.1:8090/desk-api/healthz`; its modules include `demos`. Set an optional display name with `OWNER` in the untracked `local.mk`.
4. On a host that serves Published Sites, run `make install-demo-gateway` once, and again only to ship a new gateway. It installs `demo-gateway` as its own enabled user service on 127.0.0.1:8091, with its control socket at `$XDG_RUNTIME_DIR/remote-dev-desktop/demo.sock`. Ask before reinstalling or restarting it on a host with published demos. A restart ends active streams and visitor sessions. Published sites persist in `~/.local/state/remote-dev-desktop/demo-gateway/publications.json`. When upgrading an older in-memory gateway, migrate its registrations before restarting. Check that the original links and statuses survive. The gateway keeps the reservations of static environments (`demo_publish` with `environment`) on disk, in `~/.local/state/remote-dev-desktop/demo-gateway/environments/`, one file per environment; never edit or remove them unless the user asks to release an environment. Check `curl -fsS http://127.0.0.1:8091/healthz`. Demo hosts also need HAProxy's opt-in demo routing, a wildcard DNS name and a certificate; follow [haproxy/demo-setup.md](../../../haproxy/demo-setup.md).
5. On a host that serves file transfers, run `make install-file-gateway` once, and again only to ship a new gateway. It installs `file-gateway` as its own enabled user service (512 MiB memory limit, Unix sockets only) on the private socket `$XDG_RUNTIME_DIR/remote-dev-desktop/files.sock`, mode 0600; it has no network listener and touches neither HAProxy nor the demo gateway. It refuses a storage root or socket directory that already exists and is open to the group or others, and never changes the mode of an existing directory. Transfers are kept in `~/.local/share/remote-dev-desktop/transfers/` (`inbox/`, `sessions/`, `partial/`), so a restart keeps them but cuts off uploads and downloads in progress; restart it only as part of a deployment the user asked for. Check `curl -fsS --unix-socket "$XDG_RUNTIME_DIR/remote-dev-desktop/files.sock" http://file-gateway/healthz`.
   - Agents work with transfers through the MCP tools `file_mount`, `file_unmount`, `file_list`, `file_request_upload`, `file_request_download`, `file_request_status`, `file_request_cancel` and `file_link`. A user's request to send, receive or work on files is the approval; the tools need no further confirmation.
   - When the user asks for work on files they sent, use the directory and file paths that `file_request_status`, `file_list` or `file_mount` returns, or a shared folder path (`~/.local/share/remote-dev-desktop/transfers/inbox/<id>`, or a file in it) the user gives you, and only those paths in the transfers directory. Agents are never told about the desktop's shared folders, and the file tools do not list them. Read, copy or process those files as the task needs. Keep file contents out of logs, reports, commits and messages unless the task calls for them, and never write out the contents of a transfer marked sensitive or any secret it holds.
   - The gateway manages the stored files: end transfers with `file_request_cancel` or `file_unmount`, and leave expired transfers and abandoned partial uploads to its cleanup. Do not edit or delete the stored files with other commands.
   - `file-gateway cleanup` asks the gateway on `--socket` (the installed one by default) to clean its own storage root; it has no `--root` flag. It prints one JSON object of nonnegative integer counts and exits 0, or prints nothing on stdout and exits nonzero when the gateway is not running or answers anything else. `--dry-run` removes nothing and adds `"dry_run":1`. The scheduled daily cleanup runs it; run it by hand when the user asks for a cleanup.
6. Use `make install-web` when shipping the HAProxy-hosted login page. For routing changes, follow the candidate, loopback test, backup, validation and graceful reload procedure in the repo README. HAProxy provides authentication. Keep the desktop listener on loopback and the generated proxy files private.
7. On initial setup, after changing MCP registration, or after the first `make install` with the demo or file transfer tools, run `scripts/register-code-view-mcp.py` and check the affected agent with e.g. `scripts/register-code-view-mcp.py --check kiro`. The script verifies that the installed binary offers `code_view_link`, the demo tools (`demo_publish`, `demo_list`, `demo_unpublish`) and the file transfer tools (`file_mount`, `file_unmount`, `file_list`, `file_request_upload`, `file_request_download`, `file_request_status`, `file_request_cancel`, `file_link`); an older binary fails until `make install`. Agents start the MCP server per session, so a session started before the install keeps the old tools. Enable lingering for the service account on a fresh VM so user services start at boot. Run `scripts/check-boot.sh` to verify the desktop, AoE, HAProxy, token sync and certificate renewal, and the demo and file gateways where they are installed. See the [deployment guide](../../../README.md#deploy).

## Resource protection

Resource protection is opt-in and is sized for a VM with exactly CPUs 0-15 and 62 GiB of memory; it needs systemd-oomd. It reduces contention but does not guarantee uptime. The front gets 5.5 GiB of protected memory, 5 GiB in `rddfront.slice` and its user path for AoE, desktop-server and the gateways, and 512 MiB for HAProxy. The remaining 2 GiB is for the rest of the OS, ssh included. The workloads share CPUs 0-6 and 8-14 and the rest of the memory under ceilings that overlap: Docker containers (kind included) and opted-in system services up to 32 GiB in `rddwork.slice`, AoE sessions up to 36 GiB in `background.slice`, AoE's tmux servers and demo backends up to 8 GiB in `app.slice`, tests up to 6 GiB in `rddtests.slice`. A process over its slice's maximum can be killed, and when the workloads together run the machine short, systemd-oomd kills one container, session or test run, never a front service or a tmux server. /tmp is a tmpfs capped at 8 GiB. MemoryMin keeps used memory from being reclaimed and allocates nothing in advance. CPUs 7 and 15 are kept free of workloads and stay usable by the front, the guest agent, the OS and ssh recovery. [docs/resource-protection.md](../../../docs/resource-protection.md) has the full policy.

Never put user workloads in `rddfront.slice`. It holds only the front services and what they start themselves, such as the AoE Channels worker. Agent sessions, test jobs and demo backends go in the workload slices.

Run the targets as the workstation user, never as root. The scripts call `sudo -n` themselves.

1. The preflight, install and check verify that CPU 7's SMT siblings are `7,15` and that `/sys/fs/cgroup` has `memory_recursiveprot` (from `/proc/self/mountinfo`).
2. `make plan-resources` runs the preflight, checks each capped slice's `memory.current` against its MemoryHigh, and lists the files. It exits 1 if a check fails or a file is not managed by the script.
3. `make install-resources` writes the slices and drop-ins, reloads both managers and starts `rddwork.slice`. It restarts nothing. Restart the front services one at a time in the order it prints. Before restarting `demo-gateway.service`, check Published Sites and follow the gateway deployment steps above. Before restarting `file-gateway.service`, check that no transfer is in progress. Follow the existing rules for published demos and user authorization, and avoid service interruptions.
4. On a host with Docker, `make plan-docker-resources` and then `make install-docker-resources` set `cgroup-parent` to `rddwork.slice` in `/etc/docker/daemon.json`. Restarting dockerd applies it. Restart it when no containers are active. Then probe with `docker run --rm --pull=never --read-only --network=none --memory 64m --cgroupns=private busybox:1.36 grep Cpus_allowed_list /proc/self/status`, which needs the image locally and should print `0-6,8-14`, then run `make check-resources`. Keep the probe in a private cgroup namespace. On this VM, sharing the host namespace stripped `memory_recursiveprot`, `nsdelegate` and `memory_hugetlb_accounting` from the host's cgroup2 mount (recovery is in `docs/resource-protection.md#docker`).
5. `make check-resources`, `make check-docker-resources` and `scripts/check-boot.sh` verify the result.
6. To roll back, run `make remove-docker-resources` and restart dockerd first, move application services out of `rddwork.slice`, then run `make remove-resources` and restart the front services.

Ordinary deployment (`make install` and the gateways' install targets) does not rewrite these files. `make install-web` uses sudo for HAProxy. Launch extra workloads inside a workload slice so they stay off the reserved CPUs.

```sh
systemd-run --user --scope --slice=app.slice -- python3 -m http.server --bind 127.0.0.1 18555   # a long-running app
systemd-run --user --scope --slice=background.slice -- COMMAND [ARG...]                         # batch work
scripts/bounded COMMAND [ARG...]                                                                # tests and checks, in rddtests.slice
docker run --rm IMAGE                                                                           # lands in rddwork.slice once dockerd restarted
```

## Test

| Check | Command |
| --- | --- |
| Lint, race-enabled tests, page tests and build | `CI=true make` |
| Page scripts alone | `scripts/bounded node --test web/testdata/*.test.js` |
| Published Sites: gateway client, desktop API and MCP tools, against a fake gateway socket | `scripts/bounded /usr/local/go/bin/go test -race -count=1 ./internal/demos/` |
| Demo gateway, static environment reservations included (in temporary state directories) | `scripts/bounded /usr/local/go/bin/go test -race -count=1 ./internal/demogateway/` |
| File gateway service and its `cleanup` command, against fake handlers on temporary sockets | `scripts/bounded /usr/local/go/bin/go test -race -count=1 ./cmd/file-gateway/` |
| HAProxy configuration builder | `scripts/bounded python3 -m unittest discover -s haproxy -p 'test_*.py'` |
| Resource protection scripts, also in `make test` | `scripts/bounded python3 -m unittest discover -s scripts -p 'test_*.py'` |
| Browser or custom verification | `scripts/bounded COMMAND [ARG...]` |

The Makefile wraps its build, lint and test commands. For other checks, invoke the runner directly. From an older worktree without the runner, use its absolute path from an updated checkout and keep the working directory in the worktree being tested.

For a local browser smoke test, start the candidate on a free loopback port in a separate terminal, using a scratch home to isolate session state and a minimal PATH to skip the installed agent quota CLIs:

```sh
scratch=$(mktemp -d)
scripts/bounded env HOME="$scratch" PATH=/usr/bin:/bin ./bin/desktop-server --listen 127.0.0.1:18090
```

Open `/desktop` on that port. Browser scripts also run through the runner. Close the browser and stop the preview when finished.

To try the demo tools end to end without touching the installed gateway or its published demos, run a throwaway gateway on its own port and socket, and a stand-in app, each in its own terminal:

```sh
make build build-demo-gateway                  # bin/desktop-server and bin/demo-gateway
t=$(mktemp -d); chmod 700 "$t"; echo "$t"      # private; the gateway makes $t/run itself
scripts/bounded ./bin/demo-gateway --listen 127.0.0.1:18091 --socket "$t/run/demo.sock" --state-dir "$t/state"
scripts/bounded python3 -m http.server --bind 127.0.0.1 --directory "$t" 18555   # the stand-in app
```

Then, from an AoE session (the tools act for the session in their environment), call the tools through the candidate's MCP server on that socket:

```sh
call() { printf '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"%s","arguments":%s}}\n' "$1" "$2" |
  scripts/bounded ./bin/desktop-server --demo-socket "$t/run/demo.sock" mcp https://remotedev.ws; }
call demo_publish '{"name":"smoke-test","port":18555,"root":"."}'   # the link and the id
call demo_publish '{"name":"smoke-env","port":18556,"root":".","environment":"smoke-local"}'   # a static environment, with a second stand-in app on 18556
call demo_list '{}'
call demo_unpublish '{"id":"<id>"}'
```

`--state-dir "$t/state"` keeps the throwaway gateway's environment reservations out of the installed gateway's; always pass it, since a reservation is never released on its own.

The throwaway gateway is not behind HAProxy, so its links do not open; to see the demos in the menu, start the browser smoke test's server on a free port with `--demo-socket "$t/run/demo.sock"` (another service may hold 18090; the server logs `address already in use` then). Stop the gateway and the app, then remove `$t`. To check the installed gateway instead, use `curl -fsS http://127.0.0.1:8091/healthz` and the desktop's menu; publish there only what the user asked to share.

To try the file gateway without touching the installed one or its transfers, run a throwaway instance on its own root and socket, then use its socket only:

```sh
make build-file-gateway                        # bin/file-gateway
t=$(mktemp -d); chmod 700 "$t"                 # private; the gateway makes $t/run and $t/transfers itself
scripts/bounded ./bin/file-gateway --root "$t/transfers" --socket "$t/run/files.sock"
curl -fsS --unix-socket "$t/run/files.sock" http://file-gateway/healthz
scripts/bounded ./bin/file-gateway cleanup --dry-run --socket "$t/run/files.sock"   # one JSON object of counts
```

Always pass both `--root` and `--socket` to a throwaway instance, and its `--socket` to `cleanup`: the defaults are the installed gateway's, and `cleanup` cleans the root of whichever gateway serves the socket it is given. A second instance on the same socket refuses to start. Use only made-up test files, stop the gateway, then remove `$t`.

If the runner cannot verify the limits, correct the slice installation or user-manager connection before retrying. If a job is killed, check the journal for a cgroup OOM event. A confirmed limit hit calls for reducing concurrency or splitting the check.
