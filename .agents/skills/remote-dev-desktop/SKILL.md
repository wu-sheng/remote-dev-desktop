---
name: remote-dev-desktop
description: Install, deploy, and test the Remote Dev Desktop repository. Use for desktop-server, its web UI, the opt-in demo gateway behind Published Sites, HAProxy integration, the agents' MCP tools (code_view_link and the demo tools), and resource-bounded verification on the shared development VM.
---

# Remote Dev Desktop

Run commands from the checkout being worked on. On the shared VM, agents and worktrees use the same Unix account. Each verification job gets up to **2 GiB**. All jobs started through the runner share **6 GiB** in the account’s `rddtests.slice`. A nested runner reuses the current job. The production services run separately.

## Set up and deploy

1. Install the Go version specified in `go.mod`, Node.js 18 or later, and Python 3 for the full suite. The Makefile also finds Go at `/usr/local/go/bin/go`. The VM uses systemd with a user manager and cgroup v2 memory controls.
2. Run `make install-test-slice` once as the workstation user on a new desktop VM. The target installs the persistent slice and verifies a job can run under its limits. Use `systemctl --user show rddtests.slice -p MemoryMax` to check the shared ceiling. On a machine with neither the slice nor the desktop service installed, the runner executes commands normally.
3. For an authorized release, verify the intended checkout, then use `make install` for the embedded UI and desktop-server. This restarts the user service on loopback port 8090 and never touches the demo gateway. Check `curl -fsS http://127.0.0.1:8090/desk-api/healthz`; its modules include `demos`. Set an optional display name with `OWNER` in the untracked `local.mk`.
4. On a host that serves Published Sites, run `make install-demo-gateway` once, and again only to ship a new gateway. It installs `demo-gateway` as its own enabled user service on 127.0.0.1:8091, with its control socket at `$XDG_RUNTIME_DIR/remote-dev-desktop/demo.sock`. The gateway keeps demos in memory, so reinstalling or restarting it unpublishes every demo: ask before doing it on a host with published demos. It keeps only the reservations of static environments (`demo_publish` with `environment`) on disk, in `~/.local/state/remote-dev-desktop/demo-gateway/environments/`, one file per environment; never edit or remove them unless the user asks to release an environment. Check `curl -fsS http://127.0.0.1:8091/healthz`. Demo hosts also need HAProxy's opt-in demo routing, a wildcard DNS name and a certificate; follow [haproxy/demo-setup.md](../../../haproxy/demo-setup.md).
5. Use `make install-web` when shipping the HAProxy-hosted login page. For routing changes, follow the candidate, loopback test, backup, validation and graceful reload procedure in the repo README. HAProxy provides authentication. Keep the desktop listener on loopback and the generated proxy files private.
6. On initial setup, after changing MCP registration, or after the first `make install` with the demo tools, run `scripts/register-code-view-mcp.py` and check the affected agent with e.g. `scripts/register-code-view-mcp.py --check kiro`. The script verifies that the installed binary offers `code_view_link`, `demo_publish`, `demo_list` and `demo_unpublish`; an older binary fails until `make install`. Agents start the MCP server per session, so a session started before the install keeps the old tools. Enable lingering for the service account on a fresh VM so user services start at boot. Run `scripts/check-boot.sh` to verify the desktop, AoE, HAProxy, token sync and certificate renewal, and the demo gateway where it is installed. See the [deployment guide](../../../README.md#deploy).

## Test

| Check | Command |
| --- | --- |
| Lint, race-enabled tests, page tests and build | `CI=true make` |
| Page scripts alone | `scripts/bounded node --test web/testdata/*.test.js` |
| Published Sites: gateway client, desktop API and MCP tools, against a fake gateway socket | `scripts/bounded /usr/local/go/bin/go test -race -count=1 ./internal/demos/` |
| Demo gateway, static environment reservations included (in temporary state directories) | `scripts/bounded /usr/local/go/bin/go test -race -count=1 ./internal/demogateway/` |
| HAProxy configuration builder | `scripts/bounded python3 -m unittest discover -s haproxy -p 'test_*.py'` |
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

If the runner cannot verify the limits, correct the slice installation or user-manager connection before retrying. If a job is killed, check the journal for a cgroup OOM event. A confirmed limit hit calls for reducing concurrency or splitting the check.
