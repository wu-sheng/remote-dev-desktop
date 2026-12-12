---
name: remote-dev-desktop
description: Install, deploy, and test the Remote Dev Desktop repository. Use for desktop-server, its web UI, HAProxy integration, AoE code-view registration, and resource-bounded verification on the shared development VM.
---

# Remote Dev Desktop

Run commands from the checkout being worked on. On the shared VM, agents and worktrees use the same Unix account. Each verification job gets up to **2 GiB**. All jobs started through the runner share **6 GiB** in the account’s `rddtests.slice`. A nested runner reuses the current job. The production services run separately.

## Set up and deploy

1. Install the Go version specified in `go.mod`, Node.js 18 or later, and Python 3 for the full suite. The Makefile also finds Go at `/usr/local/go/bin/go`. The VM uses systemd with a user manager and cgroup v2 memory controls.
2. Run `make install-test-slice` once as the workstation user on a new desktop VM. The target installs the persistent slice and verifies a job can run under its limits. Use `systemctl --user show rddtests.slice -p MemoryMax` to check the shared ceiling. On a machine with neither the slice nor the desktop service installed, the runner executes commands normally.
3. For an authorized release, verify the intended checkout, then use `make install` for the embedded UI and desktop-server. This restarts the user service on loopback port 8090. Check `curl -fsS http://127.0.0.1:8090/desk-api/healthz`. Set an optional display name with `OWNER` in the untracked `local.mk`.
4. Use `make install-web` when shipping the HAProxy-hosted login page. For routing changes, follow the candidate, loopback test, backup, validation and graceful reload procedure in the repo README. HAProxy provides authentication. Keep the desktop listener on loopback and the generated proxy files private.
5. On initial setup or after changing MCP registration, run `scripts/register-code-view-mcp.py` and check the affected agent with e.g. `scripts/register-code-view-mcp.py --check kiro`. Enable lingering for the service account on a fresh VM so user services start at boot. Run `scripts/check-boot.sh` to verify the desktop, AoE, HAProxy, token sync and certificate renewal. See the [deployment guide](../../../README.md#deploy).

## Test

| Check | Command |
| --- | --- |
| Lint, race-enabled tests, page tests and build | `CI=true make` |
| Page scripts alone | `scripts/bounded node --test web/testdata/*.test.js` |
| HAProxy configuration builder | `scripts/bounded python3 -m unittest discover -s haproxy -p 'test_*.py'` |
| Browser or custom verification | `scripts/bounded COMMAND [ARG...]` |

The Makefile wraps its build, lint and test commands. For other checks, invoke the runner directly. From an older worktree without the runner, use its absolute path from an updated checkout and keep the working directory in the worktree being tested.

For a local browser smoke test, start the candidate on a free loopback port in a separate terminal, using a scratch home to isolate session state and a minimal PATH to skip the installed agent quota CLIs:

```sh
scratch=$(mktemp -d)
scripts/bounded env HOME="$scratch" PATH=/usr/bin:/bin ./bin/desktop-server --listen 127.0.0.1:18090
```

Open `/desktop` on that port. Browser scripts also run through the runner. Close the browser and stop the preview when finished.

If the runner cannot verify the limits, correct the slice installation or user-manager connection before retrying. If a job is killed, check the journal for a cgroup OOM event. A confirmed limit hit calls for reducing concurrency or splitting the check.
