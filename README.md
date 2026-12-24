# Remote Development Desktop

A small web desktop for an AI agent workstation. The workstation is a remote VM where coding
agents (Claude Code, Codex, Kiro, Antigravity) run under
[Agent of Empires](https://github.com/agent-of-empires/agent-of-empires) (aoe). The desktop puts
a sign-in page in front of the aoe web dashboard and wraps the dashboard in a frame with a top
bar. A platform server, desktop-server, feeds the top bar's features.

- **Agents** shows the token, credit and plan-limit usage of every agent account aoe has
  registered on the machine, in one call.
- **File Workspaces** and the **code view** show the agents' worktrees, read-only.
- **System** charts the machine's CPU, memory, disks and network over the last 15 minutes.
- **[Auto and Leaving](docs/aoe-channels.md#auto-and-leaving)** control Slack delivery across sessions. The profile shows the time left before automatic forwarding.
- **Published Sites** gives web apps that agents run on the machine an https link each.
- **[File Transfers](docs/file-transfers.md)** moves files between the browser and the
  machine: the agents' waiting requests, labeled by session, and Shared folders for your own
  uploads, which no agent is told about (copy a folder's or file's path to give it to an
  agent).

An optional [engineering memory service](docs/ai-memory.md) shares approved guidance and searchable scheduler runbooks with AoE agents. Open **Agents → [Unified Memory](docs/ai-memory.md#memory-on-the-desktop)** to browse records, ask follow-ups and review suggested edits. Use `/new` to start fresh.

It works in a desktop browser, on a phone and as an installed home-screen app.

## Documentation

| Page | What it covers |
| --- | --- |
| [docs/architecture.md](docs/architecture.md) | the processes, network and account boundaries, boot and lifecycles, with a diagram |
| this README | each feature, the API, build and test, deploy and security notes |
| [docs/file-transfers.md](docs/file-transfers.md) | File Transfers: the desktop panel, the agents' file tools, storage, limits, cleanup and the file gateway's API |
| [haproxy/demo-setup.md](haproxy/demo-setup.md) | HAProxy routing, DNS and certificate for Published Sites |
| [deploy/demo-renewal.md](deploy/demo-renewal.md) | renewing the wildcard demo certificate |
| [docs/aoe-channels.md](docs/aoe-channels.md) | the optional AoE Channels plugin, for choosing a session and answering agent questions in Slack |
| [docs/resource-protection.md](docs/resource-protection.md) | the opt-in CPU, memory and I/O protection for the front services, and the workload slices |
| [.agents/skills/remote-dev-desktop/SKILL.md](.agents/skills/remote-dev-desktop/SKILL.md) | install, deploy and test steps for agents working on this repository |

## Overview

```
browser ──https──▶ HAProxy ─┬─ /login                    sign-in page (static, served by HAProxy)
(computer, phone,  (sign-in, ├─ /desktop, /code-view/,    ─▶ desktop-server  127.0.0.1:8090
 home-screen app)  session   │  /desk-api/
                   cookie)   ├─ /demo/… (signed in),      ─▶ demo-gateway    127.0.0.1:8091
                             │  <label>.demo.<domain>          (optional)
                             └─ everything else           ─▶ aoe dashboard   127.0.0.1:8080

desktop-server ── /desk-api/transfers ──▶ files.sock ──▶ file-gateway (optional)
desktop-server ── /desk-api/memory ──▶ ai-memory.sock ──▶ ai-memory ──▶ Qdrant (optional)

aoe ──starts──▶ agent sessions ──stdio──▶ desktop-server mcp ──▶ code view registry,
                                                                demo gateway socket,
                                                                file gateway socket
```

[docs/architecture.md](docs/architecture.md) has the full diagram, with the agents' outbound
connections, SSO for demo apps, token sync, certificate renewal, AoE Channels and the
[file gateway](docs/file-transfers.md).

- **HAProxy** handles desktop authentication. It has one user in a userlist, sets a session
  cookie after sign-in and rate-limits failed attempts. The demo gateway checks each demo's
  own session. A demo app can also require its own login.
- **`/login`** is a static page HAProxy serves itself, so signing in works even when
  desktop-server is down.
- **`/desktop`** is the desktop frame. desktop-server serves it. Its top bar (Agents, Files, System,
  Published Sites, Slack mode, connection, full screen, log out) sits above the dashboard
  in a same-origin iframe. If desktop-server is down, HAProxy sends `/desktop` to the
  plain dashboard instead. A signed-in browser tab that opens the site's root (`/`) goes to
  `/desktop`, even if an older version set the `desk_plain` cookie. The dashboard in the frame
  stays unwrapped. On Windows, "Open in app" keeps the desktop toolbar, including after a
  reload. "Full screen" opens the plain dashboard at `/?plain`. Other installed apps keep
  their plain home page. Each window makes this choice independently of shared cookies. The desktop page links the dashboard's web app manifest, so the app can be
  installed from it too. On phones the top bar's controls move into **Menu**, and a large Send
  button under the dashboard presses the dashboard's own send button once.
- **Returning after sign-in.** Launch the Windows app at `https://remotedev.ws/`.
  Opening an AoE session updates the address to `/desktop#/session/<id>`. The desktop
  retains that address through sign-in, including when Chrome carries the fragment
  onto the login page. When the embedded dashboard reports an expired token, the
  desktop opens its account sign-in page. Users do not need an AoE token.
- **Lost session connection.** When AoE shows its Reconnect button
  (`button[data-testid="acp-reconnect"]`), the connection light turns amber if the desktop
  server is online. The connection popover then offers a Reconnect shortcut that presses AoE's
  button. This reconnects the socket only and restarts or reloads nothing. If several panes are
  disconnected, the shortcut is off and you use Reconnect in the affected pane. The desktop
  watches the dashboard with one MutationObserver. If AoE reports a disconnect or delayed
  updates, or the desktop health check fails, a box appears after eight seconds. **Keep waiting**
  dismisses it until the connection recovers. **Refresh page** reloads the current page only
  when you choose it. Copy unsent text first. While offline, the box shows network advice
  instead. The desktop retries failed health checks every five seconds while visible and online.
- **Agents** groups **Overview**, **Token consumption** and **Unified Memory**.
  The toolbar button sums up all accounts at every screen width. It counts the accounts
  under 70% of their most-used weekly limit (for Kiro, monthly credits), at 70–90% and at 90% or
  more. Its tooltip and the Agents panel give each account's numbers, and 5-hour session limits
  are in the panel.
- **File Workspaces** lists the code of the sessions active in the last hour, and code links in
  the dashboard's conversations open there too. Code opens in a panel over the dashboard (see
  [On the desktop](#on-the-desktop)). **System** opens charts of the machine's health and its
  top processes (see [System](#system)). **Published Sites** lists the web apps agents
  published, with their links (see [Published Sites](#published-sites)).
- **desktop-server** is the platform, one Go binary on loopback, standard library only. Each
  feature is a module that registers its own handlers. API calls live under `/desk-api/`.
- **`desktop-server mcp`** is the same binary as a stdio MCP server that each agent starts for
  itself. It serves `code_view_link`, the Published Sites tools and the
  [file tools](docs/file-transfers.md#from-an-agent) (see
  [The code_view_link MCP tool](#the-code_view_link-mcp-tool)).
- **demo-gateway** serves Published Sites. It is a separate Go service on loopback, installed
  only on hosts that serve demos. It stores the published sites on disk and gives each its own
  host, `<id>.demo.<domain>` or a fixed `<environment>.demo.<domain>`. desktop-server and the
  agents' MCP tools reach it only on its private control socket. HAProxy's demo routing is in
  [haproxy/demo-setup.md](haproxy/demo-setup.md).
- **file-gateway** serves [File Transfers](docs/file-transfers.md). It is a separate, opt-in
  Go service with no network listener, only the private socket
  `$XDG_RUNTIME_DIR/remote-dev-desktop/files.sock` (mode 0600). desktop-server proxies the
  browser's `/desk-api/transfers` calls to it, and the agents' file tools use its private
  `/control/` API on the same socket. It keeps the files in
  `~/.local/share/remote-dev-desktop/transfers`.
- **aoe** runs as its own user service, `aoe-dashboard.service`, and starts the agent sessions.
  The optional [AoE Channels](docs/aoe-channels.md) plugin can
  [adjust Slack notifications](docs/aoe-channels.md#auto-and-leaving) when you switch between
  the desktop and your phone. In a [direct message](docs/aoe-channels.md#choose-a-session-in-a-dm), you can [search by description](docs/aoe-channels.md#search-by-description) and open a new thread. Multiple threads can share the same agent context.

## Layout

```
cmd/desktop-server/     the platform server (flags, wiring, graceful shutdown)
cmd/demo-gateway/       the demo gateway service; internal/demogateway/ is its code
cmd/file-gateway/       the file gateway service and its cleanup command; internal/filegateway/
                        is its code (storage, the browser and agent APIs, cleanup, events)
internal/platform/      Module interface, /desk-api/healthz, JSON helpers
internal/desktop/       module: serves the /desktop page
internal/usage/         module: agent account discovery, log readers, quota CLIs, /desk-api/usage
internal/codeview/      module: the code view (/code-view/{id}, /desk-api/code-view/), its root
                        registry, syntax highlighting, and the stdio MCP server agents run
internal/system/        module: the machine's CPU, memory, disks, network and top processes from
                        /proc, /sys and statfs (/desk-api/system)
internal/demos/         module: Published Sites (/desk-api/demos), the client of the demo
                        gateway's control socket, and the demo_publish, demo_list and
                        demo_unpublish MCP tools
internal/transfers/     module: the /desk-api/transfers proxy to the file gateway's socket, its
                        client, and the file_* MCP tools
internal/memory/        module: the Memory view's API (/desk-api/memory), its read-only client of
                        the ai-memory service, and questions to a restricted reader
cmd/ai-memory/          the shared memory service and its stdio adapter
web/                    desktop.html (with desktop-workspaces.js, desktop-system.js,
                        desktop-demos.js and desktop-sendbar.js inline), desktop-transfers.{js,css}
                        (the File Transfers panel), desktop-memory.{js,css} (the Memory view),
                        code-view.{html,js,css} and
                        login.html, embedded in the binary; login.html is rendered for HAProxy at
                        install; testdata/ has the page scripts' tests (Node) and their fixtures
haproxy/                build-configs.py: adds the desktop, code view and platform rules to the live
                        config; test_build_configs.py checks it on a made-up config;
                        test_demo_auth.py checks the certificate hooks; demo-setup.md: the opt-in
                        demo routing
deploy/                 systemd user units: desktop-server's, the demo gateway's and the file
                        gateway's services, and
                        the test slice; the demo certificate's Certbot hooks (aoe-demos-auth,
                        52-aoe-haproxy-demos) and demo-renewal.md
docs/                   architecture.md: processes, network and boot; aoe-channels.md: the optional
                        Slack plugin; file-transfers.md: File Transfers
scripts/                bounded (the test runner), register-code-view-mcp.py, check-boot.sh
```

## API

All calls need a signed-in session (HAProxy returns 401 otherwise).

| Call | What it does |
| --- | --- |
| `GET /desk-api/healthz` | `{"ok":true,"modules":["codeview","demos","desktop","memory","system","transfers","usage"]}` |
| `GET /desk-api/usage` | the latest usage report for every account (below) |
| `POST /desk-api/usage/refresh` | asks for fresh plan limits now, except those fetched under a minute ago; `202 {"refreshing":["claude", …]}` |
| `GET /desk-api/system?run=<run>&since=<seq>` | the machine's newest gauges and the samples after `since` of `run`, all of the last 15 minutes without them (see [System](#system)) |
| `GET /desk-api/system/processes?sort=cpu\|memory&limit=<1–30>` | the top processes by CPU (the default) or resident memory, 10 by default: `{"sort", "at", "interval_seconds", "total", "processes": [{"pid", "name", "user", "state", "threads", "cpu", "memory"}]}` |
| `GET /code-view/{id}` | the code view page for a root (`?file=<path>&line=<n>` opens a file at a line) |
| `GET /desk-api/code-view/sessions/{session}` | the checkouts an aoe session works in, the main one first (see [Where roots come from](#code-view)): `{"session", "title", "roots": [{"id", "name", "path", "branch", "detached", "git", "primary", "href"}], "note"}` |
| `GET /desk-api/code-view/sessions` | every untrashed aoe session as `[{"id", "title"}]`, by title; the desktop no longer reads it (File Workspaces reads aoe's own list), it stays for pages opened before |
| `GET /desk-api/code-view/roots/{id}` | a root's `{"id", "name", "branch", "detached", "git", "href"}`, without its path |
| `GET /desk-api/code-view/roots/{id}/tree?path=<dir>` | one directory: `{"path", "entries": [{"name", "type", "size", "target"}], "truncated"}` |
| `GET /desk-api/code-view/roots/{id}/file?path=<file>` | a file: `{"path", "size", "lang", "text", "lines", "tokens", "kinds", "truncated", "binary"}` |
| `GET /desk-api/code-view/roots/{id}/find?q=<text>&scope=all\|changes&changes=worktree\|main` | file names matching `q`, ranked: across the tree (`all`) or within a Changes scope (`changes`): `{"query", "scope", "results": [{"path", "name", "dir"}], "total", "truncated", "git"}` |
| `GET /desk-api/code-view/roots/{id}/changes?scope=worktree\|main` | the working tree's changes, or the commits compared with `main`: `{"scope", "changes": [{"path", "orig", "status", "short", "staged", "unstaged", "untracked"}], "state", "branch", "base", "ahead", "truncated"}` |
| `GET /desk-api/code-view/roots/{id}/diff?scope=worktree\|main&path=<file>&side=staged\|unstaged` | one change's read-only diff: `{"scope", "path", "orig", "side", "status", "state", "left", "right", "diff": {"hunks": […], "added", "removed", "truncated"}}` |
| `GET /desk-api/channels` | workstation Slack mode, revision, connection status and optional `autoInMs` until forwarding |
| `POST /desk-api/channels/mode` | select `auto` or `leaving` for all sessions while Slack is connected |
| `POST /desk-api/channels/heartbeat` | report an open or closing desktop tab and explicit dashboard activity |
| `GET /desk-api/demos` | the published sites, by name (see [Published Sites](#published-sites)): `{"demos": [{"id", "name", "url", "status", "session_title"}]}`, with `url` the demo's own origin (`https://<id>.demo.<domain>/`, or `https://<environment>.demo.<domain>/` for a static environment; `""` when the gateway's link is not of the expected shape) and `session_title` only while aoe has the session that published the site; `503 {"state": "offline"}` while the demo gateway is not running |
| `DELETE /desk-api/demos/{id}` | unpublishes a demo, whichever session published it; the app keeps running. Needs `X-Desk-Request: 1` and the site's own `Origin`, otherwise `403`; `204` when done |
| `/desk-api/transfers…` | File Transfers: list, create, upload, download, ZIP, complete, mount, unmount and delete, proxied to the file gateway (see [its API](docs/file-transfers.md#api)); `503` while the gateway is not running |

| `GET /desk-api/memory?repo=<owner/name>&task=<task>` | the approved shared memory records of a scope, or all of them: `{"records": [{"path", "version"}], "revision", "last_sync"}`; `503` while the memory service is not running |
| `GET /desk-api/memory/record?path=<path>` | one whole approved record: `{"path", "version", "text"}` |
| `GET /desk-api/memory/history` | approved changes and backup events for the latest 100 export commits. Search and session activity is excluded |
| `GET /desk-api/memory/agents` | which of aoe's agents can answer a read-only question: `{"agents": [{"name", "search", "reason", "unattended"}]}` |
| `POST /desk-api/memory/search` | matching passages without an agent, for `{"query", "repo", "task"}`: `{"passages": [{"path", "text"}]}` |
| `POST /desk-api/memory/ask` | one read-only question to one agent (see [Memory view](docs/architecture.md#memory-view)). It sends blank lines while the agent works, then `{"agent", "model", "answer", "sources", "unknown", "omitted", "shared", "revision"}` or `{"error"}`. A conversational response can also contain a proposed knowledge edit in `preview`. Both POST calls need `X-Desk-Request: 1` and the site's own `Origin` |

The code view calls are read-only (GET only). A root that is gone answers `410` with
`"state": "gone"`, one whose directory was replaced `410` with `"state": "replaced"`.

In a root, `git` marks a Git working tree, `branch` is its checked-out branch, and with
`detached` it is the short commit id of a detached HEAD instead; a directory without Git has
neither. `path` is the root's absolute directory. Only a session's root list carries it, for
File Workspaces to show; links and the code view page name a root by `id` alone.

Changes and filename search read the working tree through the installed `git`, never by
reimplementing Git. Every call is read-only and sterile: git runs against a throwaway Git
directory whose HEAD is pinned to the real one, with the checkout's index, objects and work
tree supplied through the environment, so the checkout's own config, hooks and clean/smudge
filters never run; the system and global config go to `/dev/null`, every network protocol and
lazy fetch are off, and `--no-optional-locks` with an untouched index means nothing is written.
Refs are resolved against the real Git directory with plumbing that runs no helpers. Output is
bounded (blob and diff sizes, change-list length, a timeout). A root without Git, or a machine
without git, answers with `"state": "no-git"`; a filename search still works, over every file.
`changes` reports `"state"`: `clean` (nothing to show), `unborn` (no commit yet), `no-main` (no
local `main` and no `origin/main`), `no-base` (no common history), or `same-tree` (commits ahead
of main whose files match it). `diff` reports `"state"`: `binary`, `identical`, `renamed`,
`added`, `deleted`, or empty when it has hunks; a pure rename carries no hunks, an edited rename
does. Diffs come from `git diff` itself, so a one-line change in a large file is one small hunk.

`GET /desk-api/usage` returns `{"generated_at": …, "watch": {"models": […], "efforts": […]},
"schedule": {"logs_seconds": 60, "limits_seconds": 1200}, "accounts": [Account…]}`. Each account:

```jsonc
{
  "id": "codex", "agent": "codex", "tool": "codex",   // tool is the aoe tool name
  "label": "Codex · Subscription (Pro)", "detail": "",               // detail: organization or account hint
  "quota": {                                          // the provider's plan limits
    "source": "codex session logs", "fetched_at": "…", "as_of": "…",
    "billing": "subscription", "plan": "pro", "credits": "62500",
    "windows": [{"name": "week", "headline": true, "used_percent": 99, "resets_at": "…"}],
    "note": "…", "error": "…"                         // when there is nothing to show, or a fetch failed
  },
  "usage": {                                          // what this machine recorded locally
    "unit": "tokens",                                 // or "credits" (Kiro)
    "windows": {"5h": Totals, "24h": Totals, "7d": Totals, "30d": Totals},
    "models_7d": [                                    // every model used in 7 days, most recent first
      {"model": "…", "last_used": "…", …Totals}
    ],
    "daily": [{"day": "2026-12-11", …Totals}],        // UTC days, oldest first
    "files": 12, "last_activity": "…"
  },
  "active": {                                         // who used the account in the last 15 minutes
    "window": "15m",
    "sessions": [                                     // most recently active first
      {"id": "cd7e1d58e4ae4170", "name": "User Root", "group": "General", "last": "…",
       "models": ["claude-fable-5-1"], "efforts": ["xhigh"], "watched": ["claude-fable-5-1"], …Totals},
      {"name": "remote-dev-desktop", "via": "outside aoe · codex exec review", "last": "…", …Totals}
    ]
  }
}
```

`Totals` is `{input, output, cache_read, cache_write, reasoning, requests, credits}`; `input`
excludes cached input. A quota with `"source": "pending"` is still being fetched, right after
the server starts.

`active` names the sessions behind recent use. aoe records the id each agent gives its
session (Claude Code's session id, Codex's thread id, Kiro's session id) in
`profiles/*/sessions.json`; the same id is in every log line or file name, so each use maps to
the aoe session's title and group. A Claude subagent's use counts for its parent session. A run
aoe did not start (a script, `codex exec review`) is named after its working directory, with
`via` saying what started it. Antigravity keeps no local log, so it has no `active` block.

The **Token consumption** tab shows a daily heatmap by token type, account and model.
Each row uses its own scale. Hover, tap or focus a cell for exact counts. A dash means
no local record. Cache hits divide cache reads by total input including cache writes.
Output includes reasoning. Kiro credits, Antigravity quota and Bedrock catalog status
appear separately and do not contribute to token totals.

The heatmap uses the same rolling 30 days of hourly data as **Overview**, grouped by
UTC date. The first and last days can be partial. A restart rebuilds the report from
the agent logs on disk. The desktop keeps no independent archive, so removing logs
or an account can shorten the available history.

The **Overview** tab lists, per account, every model used in the last 7 days with when it
was last used, most recent first, so a model that has gone out of use sinks to the end and then
leaves. Under that come the aoe sessions that used the account (count first), each with the
models and effort levels it used, and one opens in the dashboard on click; runs outside aoe are
summed up in one line. The panel spans the available screen width. At 960 px and up,
subscriptions occupy two columns on the left and API accounts occupy the right column.
From 700 to 959 px each group has one column. Smaller screens stack the groups.
Each account appears once and empty groups are hidden.

### Bedrock catalog check

Run `AWS_REGION=us-east-1 python3 scripts/check-bedrock.py` from a shell with
`AWS_BEARER_TOKEN_BEDROCK` or `AWS_BEDROCKS_API` set. Choose the region for your key.
The script checks the active foundation model catalog, system inference profiles,
and each model’s regional availability, authorization, entitlement and agreement.
The Usage API and card list only models that pass these checks and have
on-demand access or an active inference profile. Expand the list to search by
provider, model, ID or access method. The full diagnostic snapshot stays local.
The check never invokes a model or accepts agreements.

The isolated personal launcher runs `bedrock check` with `BEDROCK_PERSONAL=1`,
`AWS_PROFILE=default` and separate AWS login and configuration paths. If the
key and login both match the account pinned in `~/.config/bedrock/account-id`,
the check uses `~/.local/opt/bedrock/bin/aws` to read estimated active AWS credits.
The Bedrock subtotal includes only grants that explicitly list the service.
A missing billing session leaves the model check available.

The desktop reads the last result, timestamp, model details and optional credit
totals from `~/.local/state/remote-dev-desktop/bedrock-catalog.json` each log scan.
Keys, account IDs and grant details stay outside the report. To enable **Check access**
on a host with the personal launcher installed at `~/.local/bin/bedrock`, install
`deploy/desktop-bedrock-check.service` under `~/.config/systemd/user/`, run
`systemctl --user daemon-reload` and run `bedrock check` once. The button starts the
one-shot unit in a login shell. **Refresh limits** leaves Bedrock unchanged.

### Watched models and efforts

Some models and effort levels are for specific demand only. desktop-server flags every session
that used one in the last 15 minutes (`watched`); the desktop lists those sessions at the top of
the Agents panel, shows the watched models and efforts in orange in every session's list, and
rings the Agents button in orange while there are any. The watch list is
set by flags: `--watch-models` takes glob patterns over model ids, matched case-insensitively
with `.` and `-` alike (default `*fable-5*`: Fable 5, 5.1 and 5.2), and `--watch-efforts` takes
effort levels (default `ultra`). Claude Code records the effort on each transcript line and Codex
in each turn's context; Kiro records none.

## Code view

`/code-view/{id}` shows one directory on this machine, a *root*: a Git worktree or any project
directory. It reads the files as they are on disk, so uncommitted and new files show. The page
has a directory tree that loads one directory at a time, colored source with line numbers, and
links: `?file=src/main.go&line=42` opens a file at a line, clicking a line number puts that line
in the address bar, and "Copy link" copies it. Query parameters, not a `#fragment`, carry the
file and line, so a link still lands on its line after the sign-in page.

**Roots and their ids.** A root is known by an opaque id, 16 random base32 characters, kept in
`~/.local/state/desktop-server/code-view-roots.json` (mode 600; `--state-dir` moves it). The id
says nothing about the path and stays the same across sessions and restarts. One id names one
directory: two worktrees of a repository are two roots, and a directory without Git is a root
too. With the id, the registry records the directory's identity (device, inode and, when available on Linux, birth
time; for a Git working tree also its Git directory's). A checkout removed and made again at
the same path is a different directory: its old id answers "replaced" (`410`) instead of
showing the new checkout, and the next registration of the path gets a new id.

**Where roots come from.** Local agent processes and desktop-server register roots. The browser sends a root ID and
paths relative to that root. When the desktop asks for a session's roots, desktop-server lists, in this order:

1. A multi-repo workspace session's worktrees, from aoe's session records (`profiles/*/sessions.json`
   next to aoe's `config.toml`), in aoe's order. Trashed sessions are left out.
2. The Git worktrees the session's tool calls worked in, the most recently used first, found
   without the agent's help (below).
3. The session's launch directory (`project_path`), unless the session has workspace worktrees or
   its whole history shows it working elsewhere only. A launch directory the session used is
   listed in 2; with no history to go by (a terminal session, or one that has not used a tool
   yet), or when the history cannot be read, it is listed here as the fallback.
4. The directories an agent linked for the session with the `code_view_link` MCP tool (below),
   those still in place. The registry keeps the latest 32 per session.

The first of 1 to 3 is the session's primary root. Every root keeps its id however it is found.

**Worktrees found from tool calls.** aoe keeps a structured-view session's events in
`acp_events.db` next to its `config.toml`. desktop-server reads it read-only with a small Python
helper embedded in the binary (`internal/codeview/acp_paths.py`, run as `python3 -I -S` with the
standard library's `sqlite3`), since Go's standard library has no SQLite. The helper selects
only tool call events, and of them only the tool call ids, kinds, error flags and the path
fields: the arguments' `file_path`, `filePath`, `path`, `cwd`, `working_dir`, `working_directory`,
`workdir` (Codex) and `operations[].path`, the edit `diffs[].path`, and the `filePath` of the file
a tool's metadata names (Claude Code's `toolResponse.file`, and `bashEditDiff.files[]` for the
files a shell command edited). A Write whose argument preview was cut short still gives its
file, as the preview's first key. Messages, prompts, commands, titles, tool output, diff text and file
contents are never selected. A path counts when its tool call (a read, edit, delete, move,
search or command) completed without an error, and while it still exists: a file of a worktree
removed since says nothing about the checkout around it. desktop-server then takes the Git working tree
holding the path: the nearest directory with a `.git` entry, allowed as a root, whose
repository (its common Git directory) is one of the session's own, from its launch directory,
workspace worktrees and linked roots (a linked root only while it is still the directory
registered). Only a repository's main working tree (a `.git` directory of its own) and a linked
worktree its repository records back count; a `.git` file pointing straight at a Git directory
does not. A session with no repository of its own, such as one launched in a scratch directory,
has its history left unread. So a session finds every worktree of its repository it works in, inside the main
checkout (`.worktree/eval-pages`) or anywhere else, and never another repository's checkout or
Git's own data. Two sessions in one repository each list the worktrees they used.

Each session's history is read once, in windows of 100,000 events, and after that only from
the last event read, when the store's files changed; a history aoe replaced (a new store, or a
rewritten one) is read again from the start. Per session the last 512 paths are kept in
memory, for at most 256 sessions. On a 199,000-event session the first read takes about a
second and later ones a few milliseconds. A read gets 8 seconds per request, and the next
request goes on where it stopped. Without `python3`, or when the store cannot be read, a session
keeps what was read before and lists its launch directory too.

Never a root: `/`, the home directory or a directory above it, `/etc`, `/proc`, `/sys`, `/dev`,
`/run`, `/boot`, the home directory's configuration and credential directories (`~/.ssh`,
`~/.config`, `~/.local`, `~/.aws`, `~/.claude`, `~/.codex`, `~/.kiro` and the like) and
desktop-server's own state. A session whose directory is the home directory gets no code link.

**What the page can read.** Every call opens the root, works through Go's `os.Root` (no path,
symlinks included, can lead outside the root), on Linux checks where the kernel actually opened
the file, and closes everything before it returns: nothing stays open, cached or watched, and no
process runs per view. A symlink leading outside the root is listed but not opened. `.git` is
never listed or read, not even through a symlink. FIFOs, sockets and devices are listed as
special files and never opened for reading; opens use `O_NONBLOCK`, so none can wait. Reads are
bounded: up to 1 MiB and 10,000 lines per file, coloring for displayed text up to 256 KiB, 2000 entries per
directory, and at most 8 calls at a time. A file with a NUL byte in its first 8000 bytes is
shown as binary.

**Highlighting** runs in desktop-server: a small lexer per file type (Go, JavaScript and
TypeScript, Python, Rust, Java, Kotlin, C and C++, C#, Swift, Ruby, PHP, shell, SQL, Lua, Scala,
Dart, Protocol Buffers, Groovy, HCL, Makefiles, Dockerfiles, JSON, YAML, TOML, INI and other
config files, HTML/XML/SVG, Markdown, CSS/SCSS, diffs; by file name, extension or `#!` line)
marks ranges of the text. The page, its script and its style sheet are embedded in the binary
and served from it; the page puts the text in the document as text and colors the ranges.

**Files, Changes and search.** The page has two tabs. **Files** is the directory tree, or, while
a name is typed in the search box, the file names that match it, ranked, across the whole tree
(for a plain directory too). **Changes** has two scopes: **Working tree** lists the staged,
unstaged and untracked changes, with renames and deletions; **Compared with main** lists the
files this branch changed since it left `main` (or `origin/main`). Both scopes show the changed
files in their folders (**Tree**, the default) or as one list of paths (**List**); the browser
keeps the choice. In Tree each Staged, Unstaged and Untracked section has its own folders,
folders before files, and a folder holding only one folder is one row (`src/pkg`); a folder
button opens and closes it, and folders stay as left while the page is open. A renamed file sits
under its new path with the name it came from. The search box filters the changed files in place,
by their path or the path they were renamed from: in Tree every folder with a match opens, and
clearing the filter brings the folders back as they were. Clicking a change shows its read-only
diff beside the tree: the staged
or the working-tree edit, or the committed change against main, as git's own hunks; a pure
rename says so, an edited rename shows its hunks. From a diff the file's current contents are one
click away. The tabs, search and scopes live in the files panel, which widens with the window
(a quarter of it, 280 to 440 px) and is a drawer on phones.

### On the desktop

The toolbar has **Agents**, **Files**, **System** and **Published Sites**. On phones,
open **Menu** for these controls and **Menu → Agents → Unified Memory** for shared records.
The Agents button shows green, yellow and red account counts. Code is reached through File
Workspaces, a dropdown, and through code links in the dashboard's conversations.

**File Workspaces** opens directly under its button, its left edge on the button's when it
fits and moved left until it does otherwise. On phones, where the button is in the Menu
dropdown that closes as File Workspaces opens, it opens under the Menu button. It is as wide as
880 px or the window allows, inside the screen's safe areas, follows its button as the window
is resized or the phone turned, and never scrolls sideways. Opened from the keyboard or on a
phone, it takes the focus; Escape closes it and gives the focus back to its button.

It lists the aoe sessions active in the last hour: Running, Starting or Waiting
now, or created, last accessed or gone idle at most an hour ago. It reads aoe's own live list,
`GET /api/sessions?state=untrashed` on this site (the dashboard's API, signed in through
HAProxy like the dashboard), and groups and orders the sessions as aoe's sidebar does, by the
grouping and sort aoe shares with every client (`sidebar_view`):

- **By group** (`group_by: "group"`): one header per Group, named by its full path
  (`work / api`), Ungrouped first.
- **By repository** (`group_by: "project"`): one header per repository, its sessions split
  into their Groups. Ungrouped sessions, and a Group named after its repository, go straight
  under the header. Sessions over several repositories are under Multi-repo, scratch sessions
  under Scratch (never split into Groups); those two come last.
- Under the Custom sort, headers and rows follow aoe's shared orders (`group_order`,
  `repository_order`, `workspace_ordering`), with pinned rows first and archived or snoozed
  ones last; Newest first and Name sort as aoe does. Sessions on one branch of a repository
  stay together, as in aoe's rows.

The grouping and order come from every session, so a session shows where aoe shows it; the
hour only decides which sessions are listed. The grouping is a port of aoe v1.27.0's web
dashboard (`useWorkspaces`, `useRepoGroups`, `sidebarGroups`, `sidebarSort`, `groupOrder`).
While the menu is open it reads the list again every 30 seconds, so the hour moves on, and
keeps the sessions you opened open. The session open in the dashboard is opened to start with.
A session opens to the worktrees it works in, as found from its tool calls (see
[Code view](#code-view)), the one it worked in last first; opening it again reads them anew,
and the open sessions' worktrees are read again every 30 seconds. Each row shows what the root is (a branch icon for a Git
worktree, a commit icon for one with a detached HEAD, a folder for a directory without Git;
screen readers hear it as text), its name, its branch (or "detached at" its commit; a branch
named exactly like the folder is not repeated) and its full path on this machine, wrapped rather
than cut off. The root's id is only in the link. One worktree can be listed under several
sessions.

**Recent**, at the top, is the code viewed in this browser, by worktree: each worktree once,
the one viewed last first, with the files viewed in it under it, newest first, each at the line
last shown and marked "Viewed 23 min ago". A worktree opened but with no file viewed yet is
listed on its own. Each worktree's heading names the AoE sessions it belongs to by title
("AoE session: ai-agent-observability"), each listed session once, so two checkouts of one
session both name it and a checkout two sessions share names both. Opening a file again moves
it up rather than adding it twice; the list keeps at most 5 files per worktree and 30 in all.
Recent shows only the worktrees of the listed sessions, with their name, branch, path and
sessions as the session list and root lists read now give them, so a renamed session or one
that left the hour shows as such, also for entries kept by older versions of the pages. The
list in the browser holds ids, names, branches, files and lines, no paths and no sessions.

**The code panel.** A plain click on a worktree or file link in File Workspaces, or on a code
view link of this site in the dashboard, such as an agent's link in a conversation, opens the
code in a panel over the dashboard. The dashboard stays loaded under
it, with its live session; the panel is the code view page in a same-origin iframe. The links
keep their real addresses: right-click to copy one, and a click with a modifier key or the
middle button opens a new tab or window as before; the panel's **New tab** button has the
address of the file and line shown. The panel takes the whole width at 900 px and below, and
95% of it above, up to 2600 px on ultrawide screens, leaving a strip of the shaded dashboard. **Close**, Escape (in the panel too), the shaded dashboard beside it, or the
browser's Back closes it; closing removes the iframe. Opening adds one history entry, and the
code view in the panel moves between files in it, so Back closes the panel rather than walking
through files. Focus moves to the panel and back to the link that opened it. In the panel, the
code view's home button closes the panel instead of loading the desktop again over itself; in
any other frame on this site it opens the desktop in a new tab.

### Access to external services

Use the service's MCP connector or API from the agent session. The desktop does
not host a remote browser or share browser sign-ins with agents. For a service
that requires interactive authorization, complete its sign-in in your own browser.

### The `code_view_link` MCP tool

`desktop-server mcp https://remotedev.ws` is an MCP server on stdio, registered with AoE as
`desktop-code-view`. It serves `code_view_link`, the Published Sites tools (`demo_publish`,
`demo_list`, `demo_unpublish`; see [From an agent](#from-an-agent)) and the file tools
(`file_request_upload`, `file_request_download`, `file_mount`, `file_unmount`, `file_list`,
`file_request_status`, `file_request_cancel`, `file_link`; see
[docs/file-transfers.md](docs/file-transfers.md#from-an-agent)).
`code_view_link(root, file?, line?)` returns a complete link such as
`https://remotedev.ws/code-view/k3jx…?file=src/main.go&line=42` that an agent can post in its
session.

- `root`: a directory, absolute or relative to the agent's working directory, or a root id from
  an earlier link. A directory inside a worktree resolves to the worktree (the nearest directory
  holding `.git`, or an already registered root), so each worktree keeps one link.
- `file`: a file or directory in the root, relative to `root` or absolute.
- `line`: a 1-based line number in `file`.

The tool checks what it links: the file must be in the root (symlinks included) and the line
within the file; failures come back as tool errors the agent can read. It finds the aoe session
it works for from `AOE_INSTANCE_ID` (terminal sessions) or the name of `AOE_ARTIFACT_DIR`
(structured view), in its own environment or, on Linux, its ancestors' (Codex starts MCP
servers with a trimmed environment), and checks it against aoe's session records.

Agents do not need it for File Workspaces to list the worktrees of a structured-view session's
repository: those are found from the session's tool calls. The tool's description tells agents
to link a checkout themselves only when the desktop cannot see it that way (a clone of another
repository, or a terminal session's checkout), and otherwise to use it for links they post.

Use the repository's [registration script](#agent-registration-and-vm-startup) to register
and verify the tools. To remove their AoE registration, run `aoe mcp remove desktop-code-view`.

## System

The top bar shows CPU usage and used/total memory in GB beside File Workspaces (in **Menu**
on phones). Select these readings to open **System**. It shows charts of CPU, memory, disk I/O,
network and disk space over the last 15 minutes, each filesystem's free space, and the top
processes on demand. The detailed memory chart uses binary units (GiB).
desktop-server reads it all itself, from Linux's `/proc` and `/sys` and `statfs`, with the
user's own rights; nothing is installed or run for it.

**What each chart shows.**

| Chart | Lines | Source |
| --- | --- | --- |
| CPU | Used (user, nice, system, irq, softirq), I/O wait and Steal, in % of all CPUs; the CPU count and the 1, 5 and 15 minute load | the `cpu` line of `/proc/stat`, `/proc/loadavg` |
| Memory | Used (total minus available), and Swap used when there is swap; "available of total" | `MemTotal` and `MemAvailable` of `/proc/meminfo` (before Linux 3.14: free + buffers + cache) |
| Disk I/O | Read and Write in bytes per second, summed over the physical disks | `/proc/diskstats`, sectors of 512 bytes |
| Network | Receive and Transmit in bytes per second, summed over the physical interfaces | `/proc/net/dev` |
| Disk space | Used % per disk filesystem (up to six lines), and below it each one's free and total size with a bar | `/proc/self/mountinfo` and `statfs` |

Sizes and rates are in binary units (KiB, MiB, GiB), as `free -h` and `df -h` show them. A
rate's scale is a round number above the chart's peak, at least 1 KiB/s. Disk space follows
df: *Free* is what an unprivileged user can still write, and *Used %* is used over used plus
free, so the blocks reserved for root count in neither.

**Counting each byte once.** A read from an LVM volume on a partition of a disk shows in
`/proc/diskstats` three times, and a container's traffic crosses its veth, a bridge and the
real interface. So the totals sum only:

- **Disks:** the whole disks of `/sys/block` that are not virtual (`/sys/block/<name>` does not
  lead under `/sys/devices/virtual/`). Partitions are not in `/sys/block`; device-mapper (LVM,
  dm-crypt), software RAID, loop (snaps), zram, ram and nbd devices are virtual, and their I/O
  is counted on the disk below them. An NVMe multipath head counts, as the kernel hides its
  paths. On this VM: `sda`, without `sda1`, `sda13`, `sda15` or the snaps' `loop0`–`loop7`.
- **Interfaces:** the interfaces backed by a device (`/sys/class/net/<name>/device`): a NIC or
  a VM's virtio or ENA interface. Loopback, bridges (`docker0`, `br-…`), veth pairs, tunnels,
  VLANs and bonds have none; their traffic is local or crosses a physical interface too. Where
  no interface has a device (inside a container), every interface but loopback and bridges
  counts. On this VM: `ens4`, without `lo`, `docker0`, the `br-…` bridges and the `veth…` pairs.
- **Filesystems:** disk filesystems mounted from a `/dev` device (ext2–4, XFS, Btrfs, F2FS, VFAT,
  exFAT, NTFS and the like, and ZFS datasets), once per filesystem at its shortest mount point
  (bind mounts and Btrfs subvolumes share their space). tmpfs, overlay, squashfs (snaps, always
  full), network and FUSE filesystems are left out. At most 24 are listed.

The panel says which disks and interfaces it sums. The call reports them too
(`counted.disks`, `counted.interfaces`).

**Rates and counter resets.** A rate is a counter's change between two samples divided by the
time between them, measured on the monotonic clock, so a change of the wall clock does not
skew it. A device is summed only when it is in both samples and its counters did not go down;
a disk re-created, an interface brought down and up, or a counter that wrapped is left out of
that one interval and counts again from the next. With no device left to sum, or CPU counters
that went down (CPUs taken offline), the sample has no value there, and the chart breaks its
line rather than draw a spike. A source that cannot be read at all is reported by name
(`errors.cpu`, `errors.memory`, `errors.disk`, `errors.net`, `errors.filesystems`) and the card
says "Unavailable" with the reason; the others still show.

**Sampling.** desktop-server takes a sample when it starts and then every 5 seconds until it
stops, whether or not anyone watches, and keeps the last 15 minutes of them in memory (at most
182); nothing is written to disk, so after a restart the history starts empty. Requests only
read these samples and never take one; one that arrives before the first sample, right at
startup, waits for it. The toolbar and panel share one request every 5 seconds while the
page is visible. Closing the panel stops process reads. Hiding the page pauses all system
reads until it becomes visible again. After the initial 15 minutes of history, each
client sends the run and the last sample number it has (`?run=…&since=…`) and gets only the
newer ones; a different run (the server restarted) gets everything and the panel starts its
charts over. If the wall clock is set back, no sample is served from the future: the server's
next sample starts a new run, which the panel takes as a restart. Every chart spans the same 15
minutes, also while the history is shorter: the time before the server's first sample stays
empty. Samples more than 15 seconds apart start a new run of the line, so a stall shows as a
gap instead of a rate averaged over it. After failed calls the panel waits 5, then 15, then 30
seconds, keeps the last numbers on show and says it is not answering.

Each sample is `{"seq", "t", "start", "cpu": {"used", "iowait", "steal"}, "memory": {"total",
"available", "used", "swap_total", "swap_used"}, "disk": {"read", "write"}, "net": {"receive",
"transmit"}, "fs": {"<mount>": <used %>}}`, with `t` in Unix milliseconds, rates in bytes per
second and `null` for a value it does not have; `start` marks a sample that starts a run (no
rates). The report around them is `{"run", "every_seconds", "window_seconds", "now", "host":
{"cpus", "load", "uptime_seconds"}, "counted": {"disks", "interfaces"}, "filesystems": [{"mount",
"type", "source", "size", "used", "free"}], "samples": […], "errors": {…}}`.

**Top processes** is the last card of the panel. Nothing is read until its **Load processes**
button is pressed, which shows the list and reads it at once. Once a list is in, the button
reads **Refresh processes** (an immediate read) beside the time of the list and a **Hide**
button. While a read is out, the button says "Loading…" or "Refreshing…" and a second press
reads nothing more; after a failure it offers **Retry**, and a failed refresh keeps the last
list on show. The list shows by CPU or by memory the top 10, each with its short name, owner,
pid, thread count, CPU share and resident memory. It comes from `/proc/<pid>/stat` and the
owner of `/proc/<pid>` only; command lines, environments and every other per-process file are
never read, so the list holds nothing an argument or a variable could leak, and it needs no
root (a process hidden by `hidepid` is simply not listed). CPU is the share of one CPU over the
interval, as `top` shows it, so 200% is two CPUs: the time since the last list, when one was
taken in the last 30 seconds, otherwise a reading one second apart (the first list takes that
second). Lists asked for within 2 seconds of each other share a reading, and concurrent
requests wait for one reading instead of each scanning `/proc`. While the list is shown, it
refreshes with the charts, except within 2 seconds of the last list (after a Refresh, say), so
no list is read twice; Hide, closing the panel or a hidden page stops it.

**Layout.** The panel is centered under the top bar, as wide as the window allows up to
1400 px, and scrolls inside itself, never sideways. Its cards are three to a row from 1400 px
(a MacBook's default screen), two from 760 px, and one column below that, an iPhone held
upright included; on phones the top bar's Menu opens it, and the buttons grow to touch size.
Each chart has its scale (top and middle lines), its time axis, and a legend that gives every
line's latest value as text. The second and third lines of a chart are dashed and dotted, and
the legend draws each line as it is drawn, so no line is told apart by color alone. Each chart
is an image for screen readers with a summary as its name ("CPU over the last 5 min: Used 12%
now, peak 31%; …"), the panel's status ("Live · every 5 s", "Paused", "Not answering") is a
live region, the process table has a caption and column headers, and the sort buttons say which
is pressed. The processes card's status line is a live region too: it reports a list loaded by
hand, its sort and time, and read errors, but not the refreshes with the charts. Opened from
the keyboard or on a phone, the panel takes the focus; Escape, Close or a click outside closes
it and gives the focus back to its button. Before the first answer it says it is reading the
machine; with no answer it offers Retry.

## Published Sites

A demo is a web app an agent runs on this machine, published at an https link of its own so
it can be opened from anywhere the desktop can. Opening a demo asks for the desktop's sign-in
first. The app then shows in its own origin, `https://<id>.demo.<domain>`, and asks for its
own login as it always did, if it has one. Publishing does not add a login to the app or
change it. An app without a login of its own is open to everyone who can sign in to the
desktop.

Demos need the demo gateway, an opt-in service (see [Deploy](#deploy)), and HAProxy's demo
routing with a wildcard DNS name and certificate (see
[haproxy/demo-setup.md](haproxy/demo-setup.md)). Without the gateway, the menu says it is not
running and the agents' tools report it.

### On the desktop

**Published Sites (N)**, after System in the top bar (**Menu → Sites** on phones), counts
every published site, including offline apps. It checks on page load, every 30 seconds while
visible, when returning to the page, when opening the menu and after unpublishing. Each
row shows a status dot and the site's name, which opens it at its own origin in a new tab, and
"From <session>" when aoe still has the AoE session that published it; a site whose app is not
answering says so. The link's full address is in its tooltip, and a right-click or long press
copies it.

**Unpublish** asks first, then ends the demo's public access at once: its link stops working
for everyone. The app keeps running on its port. The desktop's owner can unpublish any
session's demo here. Nothing can be published from the desktop: only agents publish.

### From an agent

The MCP server agents already run for `code_view_link` (see
[The code_view_link MCP tool](#the-code_view_link-mcp-tool)) also serves these tools:

| Tool | Example arguments | What it does |
| --- | --- | --- |
| `demo_publish` | `{"name": "ai-agent-monitoring", "port": 3000, "root": "."}` | publishes the app listening on `127.0.0.1:3000` and returns its link and id |
| `demo_publish` | `{"name": "dashboard", "port": 3000, "root": ".", "environment": "observability-local"}` | publishes it at the static environment `https://observability-local.demo.<domain>/` (see [Static environments](#static-environments)) |
| `demo_list` | `{}` | this session's demos with their ids, links, ports, roots, branches, environments and status; other sessions' demos are only counted |
| `demo_unpublish` | `{"id": "<id>"}` | ends one of this session's demos; the app keeps running |

- Start the app first, listening on `127.0.0.1:<port>` (IPv4 loopback, as this user, on a
  port from 1024 to 65535). The gateway checks that listener when it publishes and refuses
  anything else: nothing listening, an IPv6 or all-interfaces socket only, another user's
  listener, or one of the desktop's own ports (8080, 8090, 8091, 18443). The tools never
  connect to the app themselves.
- `name` is the demo's slug: lowercase letters, digits and hyphens, at most 63. The link is the
  demo's own origin, `https://<id>.demo.<domain>/`, with the desktop's port when it has one.
  The id tells apart demos of one name published from different worktrees or sessions. The
  gateway's signed-in entry, `https://<domain>/demo/<name>/<id>`, keeps working: the direct
  link goes through it while the browser has no session for the demo yet, so the desktop's
  sign-in comes first and the app's own login after it on either link.
- `root` is the worktree or project directory the app is served from, absolute or relative to
  the agent's directory. It must be a worktree of one of the session's repositories, or a
  directory inside the session's own directories or the roots it linked with
  `code_view_link`. A directory inside a worktree counts as the worktree.
- The session is always the agent's own, found as `code_view_link` finds it and checked on
  every call: it must be in aoe's records and not archived. No tool takes a session argument.
  An agent can unpublish only its own session's demos.
- Publishing the same name, port and root again returns the same demo and link. The same name
  and root on another port is refused while the old demo's app still listens; once it has
  stopped, the new demo replaces it.
- Every failure is a tool error saying what to fix: a bad name, port or root, the session,
  the gateway's refusal, or a gateway that is not running. When the gateway reports the app
  offline right after publishing, the error gives the link and the id to unpublish. A demo
  whose link the gateway gave in the wrong shape is taken down again, unless it was published
  before.

Agents publish only when the user asks to share or demo a running app, and post the link the
tool returns.

### Static environments

An SSO provider accepts only callback URLs that are registered in advance. A random `<id>`
host changes with every publication, so an app that signs in through SSO needs a fixed
address. For such an app, `demo_publish` takes an optional `environment`, and the demo is
served at `https://<environment>.demo.<domain>/`. A demo published without `environment` gets
its random host as before.

```json
{"name": "dashboard", "port": 3000, "root": ".", "environment": "observability-local"}
```

This publishes the app on `127.0.0.1:3000` at `https://observability-local.demo.remotedev.ws/`.
For Google sign-in, add `https://observability-local.demo.remotedev.ws/auth/callback` to the
authorized redirect URIs of the app's OAuth client, and set the app's own callback URL to the
same address.

- **The name.** An environment is one DNS label of lowercase letters, digits and inner
  hyphens, at most 63 characters. Dots, schemes, ports and paths are refused. So is any label
  of 16 characters from `a`–`z` and `2`–`7`, because that is the shape of a random demo id.
- **The reservation.** The first successful publication of an environment reserves it on this
  machine for its project. A Git repository is one project, named by its common Git directory,
  so its main working tree and every linked worktree count as the same project. A directory
  without Git is a project of its own. The reservation names no AoE session. No other project
  can ever publish the environment, even after it is unpublished or the gateway or the machine
  restarts. A reservation, once recorded, survives a later failure to save the publication.
- **Publishing again.** The same publication again returns the same demo. An environment
  serves one demo at a time, and while that demo's app still listens, every other publication
  of the environment is refused. After the demo is unpublished, or its app stops or restarts,
  the project can publish the environment again from any of its worktrees or AoE sessions and
  on any port. The gateway never routes to a different listener just because its port matches.
- **Reconnecting an app.** The same session reconnecting the same name, worktree, port and
  environment keeps its id. Changing any of those or publishing after unpublishing creates a
  new id. The environment host stays the same. Switching listeners ends previous visitor
  sessions and streams. The demo is served only at its environment's host.
- **SSO callbacks.** A callback that arrives without a gateway session is a GET with the code
  in its query. It goes through the desktop's sign-in and comes back to the same path and
  query. The gateway refuses POSTs from other sites, so the `form_post` response mode does not
  work. Use the query response mode, which OpenID Connect uses by default for the authorization
  code flow.
- **Where reservations are kept.** Each environment has one file,
  `~/.local/state/remote-dev-desktop/demo-gateway/environments/<environment>.json`. When
  `$XDG_STATE_HOME` is set, the directory is under it instead of `~/.local/state`, and
  `--state-dir` moves it anywhere. The file has mode 600 in a directory of mode 700. The gateway
  writes it to a temporary file and hard-links it into place, so the file is complete or absent,
  and two publications cannot both claim one environment. If a file cannot be read or does not
  hold that environment's reservation, the environment is refused to every project until the
  operator fixes it, and the tool reports the gateway's 503. To release an environment, the
  operator removes its file. Nothing in the desktop or the tools does that.
- **Limits.** A reservation binds a project by its path on this machine. A repository that is
  moved or cloned again elsewhere is a different project. Every agent of the Unix account can
  claim an unused environment. DNS and the wildcard certificate already cover any single label
  under `demo.<domain>`, so HAProxy, DNS and the login page need no changes.

### What to know

- Sites have no expiration time. The gateway stores them in
  `~/.local/state/remote-dev-desktop/demo-gateway/publications.json` until the owner or
  publishing agent unpublishes them. A gateway restart ends browser sessions. Visitor
  sessions also end after 15 minutes. Reloading goes through the desktop sign-in again.
- Run long-lived apps as enabled systemd user services independent of the agent. A stopped
  app stays listed as offline. After an app or machine restart, reconnect with `demo_publish`
  using the same session, name, root, port and environment to preserve the link.
- For a static site with top-level assets, an enabled user service can run
  `python3 -I /path/to/scripts/serve-published-site.py --id ID --session SESSION --port PORT index.html styles.css app.js`
  in the published root. Specify every file to serve. The helper binds IPv4 loopback and
  reconnects its own socket only to the matching existing publication. It cannot recreate an
  unpublished site. Use it for ordinary sites without a static environment.
- An app in a Docker container published on `127.0.0.1` listens through root's
  `docker-proxy`, which the gateway refuses by default. To allow such a port, set
  `DEMO_ROOT_PORTS=<port>[,<port>…]` in a drop-in for the gateway's unit
  (`systemctl --user edit demo-gateway.service`).
- Configure the app for its own address, `https://<id>.demo.<domain>` or
  `https://<environment>.demo.<domain>`: its public base URL, OAuth callbacks and allowed
  origins. Its cookies stay on that host: the gateway removes a cookie's `Domain`, so a cookie
  meant for a wider domain becomes host-only.
- Agents under one Unix account share its rights, including the gateway's control socket.
  Session ownership keeps sessions from unpublishing each other's demos by mistake; it is not a
  boundary between agents. Run only trusted agents under this account.

## Where the numbers come from

Accounts are each installed agent's default login plus every aoe tool with its own config
directory (`[session.agent_config_dir]` in aoe's `config.toml`, mapped to an agent by
`[session.agent_detect_as]`), so a second Claude Code login registered in aoe shows up as its
own account.

| Agent | Local usage | Plan limits |
| --- | --- | --- |
| Claude Code | `<config dir>/projects/**/*.jsonl`, each API message counted once per account by its id | `claude -p /usage`, run per account with no user settings and no session kept |
| Codex | `$CODEX_HOME/sessions/**/rollout-*.jsonl` `token_count` events | the newest `rate_limits` snapshot in those logs |
| Kiro | `~/.kiro/sessions/cli/*.json` per-turn metered credits | `kiro-cli chat --no-interactive /usage`: the plan's credits for the month (no model is called); the empty session Kiro saves for the run is deleted with `kiro-cli chat --delete-session` |
| Antigravity | none recorded locally | `agy usage --json` |

Logs are read incrementally (every minute by default) and kept as hourly buckets for 30
days; accounts registered in aoe later are picked up on the next read. Limit CLIs run every
20 minutes per account (`--quota-every`; the desktop shows when they last ran), with a clean
environment (no aoe session variables) in a fresh private directory; failed fetches keep the last good numbers and show the error beside them.
Codex reads only the login mode from `auth.json`. API accounts show local token usage
and link to OpenAI Billing for the dollar balance. The desktop ignores stale subscription
limits for these accounts. Paid ChatGPT logins show the subscription plan, Codex credits
and the reported reset times in the browser's time zone. Claude login metadata includes
the plan, rate-limit tier and organization name. The desktop never decodes, stores or sends
the login tokens.

## Build and test

Needs Go (see `go.mod`); no other dependencies. The AoE history tests need `python3` (they are
skipped without it, except in CI). With Node.js installed (18 or later), `make`
also runs the page scripts' tests in `web/testdata/` (the last-hour filter, the grouping, the
File Workspaces menu, the code panel, the code view's Changes in Tree and List, the System
panel's charts, polling and states, the Published Sites menu, the Memory view, the lost-connection
warning, where the
desktop page sends the installed app, and what the pages do across
windows) on fixtures and a small fake DOM, with nothing fetched; without Node they are skipped,
except in CI.

```sh
make            # vet, gofmt check, tests with -race, build bin/desktop-server
scripts/bounded node --test web/testdata/*.test.js       # the page scripts' tests alone
scripts/bounded python3 -m unittest discover -s haproxy -p 'test_*.py'
scripts/bounded python3 -m unittest discover -s scripts -p 'test_*.py'   # the resource scripts, also in make test
```

On a shared host, `make install-test-slice` installs `rddtests.slice` (once; it restarts
nothing). From then on `scripts/bounded COMMAND [ARG...]` runs a command in its own 2 GiB scope
without swap in that slice. All jobs for the same Unix user share a 12 GiB cap, across agents
and worktrees. The desktop and AoE services run separately in `rddfront.slice` with resource protection enabled. The command keeps its arguments, environment, working directory, stdin and exit
status. `make lint`, `make test` and `make build` run Go through it; run other checks (Node,
Python, browsers) through it too. Where neither the slice nor desktop-server's unit is
installed, such as in CI, it just runs the command. Where either is, it runs the command
only after verifying the limits. See the [shared agent skill](.agents/skills/remote-dev-desktop/SKILL.md)
for the installation, deployment and test workflows.

## Deploy

On the VM that runs aoe, behind an HAProxy that already serves the sign-in page and proxies
aoe (see `haproxy/build-configs.py` for the rules it expects to find):

```sh
loginctl enable-linger "$USER"   # once: start the user's services at boot, without a login
echo 'OWNER = Sheng' > local.mk  # once, optional: whose desktop it is (see below)
make install                     # desktop-server as a systemd user service on 127.0.0.1:8090
make install-web                 # login page to /etc/haproxy/aoe/, check and reload HAProxy (sudo)
```

`OWNER` names the desktop: both pages are titled "Sheng's Remote Development Desktop", or
plainly "Remote Development Desktop" without it. `make install` passes it to desktop-server
(`--owner`), and `make install-web` renders the login page with it
(`desktop-server --owner … --print-login-page`). Set it in the git-ignored `local.mk`, or per
run (`make install install-web OWNER=Sheng`); it may not contain `" \ % $ |` or `&`.

desktop-server restarts whenever it exits and starts at boot. While it is down, HAProxy sends
`/desktop` to the plain dashboard.

On a host that serves [Published Sites](#published-sites), install the demo gateway once:

```sh
make install-demo-gateway        # demo-gateway as a systemd user service on 127.0.0.1:8091
```

It is a user service of its own, started at boot like desktop-server, with its control socket
at `$XDG_RUNTIME_DIR/remote-dev-desktop/demo.sock`. `make install` never restarts it, so
deploying the desktop leaves published demos alone. Upgrading from the older in-memory gateway
requires migrating existing registrations before the first restart.
Its HAProxy routing, DNS and certificate are in [haproxy/demo-setup.md](haproxy/demo-setup.md).

On a host that serves [File Transfers](docs/file-transfers.md), install the file gateway once,
and schedule its cleanup once a day (see
[Expiry, revocation and cleanup](docs/file-transfers.md#expiry-revocation-and-cleanup)):

```sh
make install-file-gateway                     # file-gateway as a systemd user service on its private socket
~/.local/bin/file-gateway cleanup --dry-run   # counts what cleanup would remove; removes nothing
```

It is a user service of its own, with no network listener, only
`$XDG_RUNTIME_DIR/remote-dev-desktop/files.sock` (mode 0600). It keeps transfers in
`~/.local/share/remote-dev-desktop/transfers`, so a restart keeps them but cuts off transfers
in progress. `make install` never restarts it. It needs no HAProxy change.

### Resource protection

On the 32-vCPU VM with 125.8 GiB of RAM, the desktop and AoE have 5 GiB of memory
protection. The OS has 3 GiB, including HAProxy and ssh. Workloads share 30 vCPUs
(0-14 and 16-30), leaving one full core free for desktop services and the OS.
Docker and kind share a 90 GiB ceiling. AoE sessions have a 72 GiB ceiling, tmux and demo
backends 16 GiB, and bounded tests 12 GiB. These ceilings overlap. Under sustained memory
pressure, systemd-oomd can stop a workload to free memory. The /tmp limit is 8 GiB.
The preflight checks CPU and memory capacity, cgroup controllers, systemd-oomd and each
capped slice's current memory. Plan, install and check verify the SMT pair (`15,31`)
and the cgroup2 mount option `memory_recursiveprot`. Run the targets
as the workstation user. The scripts call `sudo -n` themselves and restart nothing. Ordinary
deployment (`make install`) does not rewrite the protection.

```sh
make plan-resources             # preflight checks and the files it would write
make install-resources          # systemd slices and drop-ins, restart only services listed for a move
make check-resources            # compares the files and the kernel's cgroups with the plan
make plan-docker-resources      # Docker's cgroup-parent=rddwork.slice in /etc/docker/daemon.json
make install-docker-resources   # writes the key, which takes effect after a Docker restart
```

To undo them, run `make remove-docker-resources` and restart dockerd first, move application
services out of `rddwork.slice`, then run `make remove-resources`.
[docs/resource-protection.md](docs/resource-protection.md) has the policy and each setting.
`scripts/check-boot.sh` runs the resource check where the protection is installed.

The optional [signal guard and manager recovery](deploy/signal-guard/README.md)
protect desktop services from accidental signals during agent cleanup. Normal
service upgrades, explicit stops and VM reboots remain available.

### Agent registration and VM startup

After installing the feature binary, register its MCP tools from the same checkout:

```sh
scripts/register-code-view-mcp.py
scripts/register-code-view-mcp.py --check kiro
scripts/register-code-view-mcp.py --check codex
scripts/check-boot.sh
```

The registration script verifies the installed binary advertises `code_view_link`, the demo
tools and the eight file tools, and can be run again. A binary built before File Transfers
fails the check: run `make install` first.
It defaults to the installed `desktop-server` and `https://remotedev.ws`; see `--help` for overrides.
AoE forwards the global stdio registration to supported structured-view agents at session startup.
For terminal sessions, configure the agent's native MCP client with the same executable and
the two arguments `mcp` and `https://remotedev.ws`. The agent process needs access to the binary,
the worktree, the same per-user registry as the desktop service and, for the demo and file
tools, the gateways' sockets.

On the remotedev.ws VM, HAProxy runs as a system service. AoE and desktop-server run as
enabled systemd user services with lingering enabled, and so does the demo gateway where it is
installed. The web viewer is embedded in desktop-server. Each agent launches the stdio MCP
server on demand and its registration persists across boots. The token-sync path unit and
certificate-renewal timer are also enabled. Run the boot check as the workstation user to
verify lingering and those five units. Where the demo or file gateway is installed, it also
checks that unit and its `/healthz` (the file gateway's over its socket, with `curl`).
Elsewhere it says the gateway is not installed and still passes. Where
[resource protection](#resource-protection) is installed, it also runs
`scripts/desktop-resources check`. The file gateway's daily
cleanup schedule is not checked.
It does not check the optional AoE Channels plugin or Slack. Those checks are in
[docs/aoe-channels.md](docs/aoe-channels.md#verify), and
[docs/architecture.md](docs/architecture.md#boot-and-lifecycles) lists every unit and what
restarts it.

To add the desktop, code view and platform rules to the live HAProxy config (`/desktop`,
`/code-view/` and `/desk-api/` go to desktop-server, after the sign-in checks), build a candidate and a
throwaway test instance, try the test instance, then check and install the candidate. The
build directory is private: its files hold the password hash and session secrets.

```sh
(umask 077; mkdir -p haproxy/build && chmod 700 haproxy/build &&
  openssl rand -hex 12 > haproxy/build/.testpass && chmod 600 haproxy/build/.testpass)
hash=$(openssl passwd -6 -stdin < haproxy/build/.testpass)       # throwaway test password
sudo cat /etc/haproxy/haproxy.cfg | python3 -I haproxy/build-configs.py haproxy/build "$hash"
sudo haproxy -f haproxy/build/haproxy.cfg.test -db               # https://<domain>:18443

# Install only if the candidate passes HAProxy's own check.
sudo haproxy -c -f haproxy/build/haproxy.cfg.candidate &&
  sudo cp -p /etc/haproxy/haproxy.cfg /etc/haproxy/haproxy.cfg.bak-$(date +%Y%m%d%H%M%S) &&
  sudo install -m 600 -o root -g root haproxy/build/haproxy.cfg.candidate /etc/haproxy/haproxy.cfg &&
  sudo systemctl reload haproxy
```

The builder checks both results rule by rule (routing, the platform backend and its health
check, framing headers, the test listener and the maps it reads) and writes nothing unless both
pass. Running it on its own output changes nothing. When upgrading from the old `desk_plain`
rule, deploy the desktop page first so apps requesting the plain view use `/?plain` before HAProxy
stops checking the cookie. The builder preserves the `!demo_host` condition on a `--demos`
build and rejects unknown root redirects. The test instance listens on loopback only and has its own
session cookie (`aoe_test_sess`) and secret, so it neither accepts nor hands out the live
session; it still proxies to the real aoe and desktop-server.

### HAProxy connection logs

The builder replaces `no log` on `aoe_https` and uses the `log global` destination inherited
from `defaults`. If the host already serves demos, keep using `--demos` when rebuilding.
On Ubuntu, rsyslog writes to `/var/log/haproxy.log`. The packaged rule in
`/etc/logrotate.d/haproxy` rotates daily and keeps seven archives. The newest archive
stays uncompressed until the next rotation.

To inspect recent AoE session WebSockets, run
`sudo grep 'acp=1 status=101' /var/log/haproxy.log | tail`. HAProxy writes the record
when the tunnel closes. A graceful reload leaves established tunnels on the previous
worker until they disconnect. The `ms` field lists request, queue, connect, response
and total active time in milliseconds. The `term` field describes how the connection
ended from HAProxy's perspective. It cannot confirm a WebSocket close handshake.
The formats omit client addresses, paths, query strings, headers and message bodies.

## Security notes

- desktop-server has no authentication of its own. Keep it on loopback; HAProxy is the only
  way in, and it strips the bearer token it injects for aoe before proxying to the platform.
- The desktop page cannot be framed (`X-Frame-Options: DENY`, `frame-ancestors 'none'`). aoe's
  own headers are relaxed to same-origin framing only, so the desktop can embed it and other
  sites still cannot.
- The page builds all content with `textContent`; nothing from the API is parsed as HTML.
  The desktop page runs only its own inline script; File Workspaces reads aoe's session list
  from this site with the browser's own sign-in. The code panel loads only `/code-view/{id}`
  pages of this site, and closes on a message only from the code view in it, from this origin.
- The code view is read-only: its API takes GET only, and names roots by opaque id and files by
  paths inside them. Roots are registered on this machine only, by desktop-server from aoe's
  session records and by the MCP tool agents run, in a registry only the user can read or
  write. A browser can make desktop-server register a session's own directories and the Git
  worktrees of its repositories that its tool calls used (by asking for the session's roots),
  never a path of its choosing.
- aoe's event store is opened read-only (`mode=ro`, `query_only`) by the embedded helper, run
  with a clean environment, `python3 -I -S`, a timeout and a bounded output. It is given only a
  session id, numbers and the store's path, and it hands back only tool call ids, kinds, error
  flags and paths; no message, prompt, command, tool output or file content leaves SQLite.
  Errors are logged by kind, without data from the store.
- A root's absolute path is sent only in a session's root list, to the signed-in desktop,
  which shows it in File Workspaces and keeps it out of its storage. Links, the code view page
  and its root call carry the opaque id only, so a shared link says nothing about the machine's
  directories.
- The code view page runs only its own script and style sheet (`script-src 'self'`, no inline
  code), shows file contents as text, and may be framed by this site only. File and API
  responses are JSON with `X-Content-Type-Options: nosniff`.
- Changes and filename search run the installed `git` read-only and sterile: against a throwaway
  Git directory with the checkout's index, objects and work tree, so the checkout's own config,
  hooks and clean/smudge filters never run, no helper it configures is executed, no network is
  reached, and the index is not written. A diff shows only paths inside the root; blob and diff
  sizes, the change-list length and a timeout bound every call.
- System is read-only (GET only) and runs nothing: it reads `/proc` and `/sys` and calls
  `statfs` with the user's own rights, behind the same sign-in as everything else. Of other
  processes it reads only `/proc/<pid>/stat` (short name, state, CPU time, threads, resident
  memory) and the owner of `/proc/<pid>`, never `cmdline`, `environ` or any other file, so no
  argument, token or variable a process holds reaches the browser. It samples every 5 seconds,
  keeps at most 182 samples in memory, and lists at most 30 processes out of at most 32,768
  read; the panel shows mount points, device names and process names as text. Its numbers say how busy
  the machine is, which is why it sits behind the sign-in like the rest of the desktop.
- desktop-server trusts whoever reaches its loopback port, as before: on a machine shared with
  other users, they could read code view roots by id (ids are 80 random bits) or by aoe session
  id, and this machine's System numbers.
- Published Sites has no publish call over HTTP: only the MCP tools publish, on the gateway's
  control socket, which only this user can reach. The desktop's one change, unpublishing,
  needs the `X-Desk-Request` header and the site's exact `Origin`, so another site cannot
  make a signed-in browser send it. desktop-server forwards no browser cookie or header to the
  gateway and logs only the demo's id. The menu shows the demos' names and links as text and
  opens them with `noopener noreferrer`. The MCP tools never connect to the app; the gateway
  checks its listener.
- File Transfers keeps its files in `~/.local/share/remote-dev-desktop/transfers` (directories
  0700, files 0600). The file gateway listens only on a 0600 socket and accepts this user's
  connections only. desktop-server passes on only the browser API's routes, with no cookies or
  session header, and every change needs `X-Desk-Request` and the site's exact `Origin`. Files
  download as attachments, never as previews. The agent API's session scoping prevents
  mistakes between sessions. It is not a boundary against a process of the same user (see
  [Trust boundary](docs/file-transfers.md#trust-boundary)).
- Memory reads approved records only, through a client limited to the service's four read
  tools. [Signed-in knowledge review](docs/ai-memory.md#enable-browser-confirmation) uses a separate
  optional proxy socket. A human confirms the exact diff before it enters the approved queue.
  The Qdrant key and the backup's deploy key stay with the `ai-memory` account. A question
  uses a restricted CLI. Claude Code must report no tools or MCP servers. Codex, Kiro and
  Antigravity require Linux Bubblewrap and run with an isolated filesystem and shared networking. The prompt, recent context and records go to the selected provider. They are passed on
  stdin, so they are not in the process list, and the desktop excludes them from History. Records and answers are shown as text, and
  an answer gets no links. Sessions for explicit work are started by the browser through AoE's
  API, and AoE's own permissions apply to them (see
  [Memory view](docs/architecture.md#memory-view)).

## License

[Apache License 2.0](LICENSE)
