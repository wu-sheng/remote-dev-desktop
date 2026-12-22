# Architecture

This page shows which processes make up Remote Development Desktop on its VM, how they reach
each other, and where the network and account boundaries are. The [README](../README.md)
documents each feature in detail.

## The system at a glance

Dashed boxes are optional parts. Solid arrows are connections and process starts, and dashed
arrows are optional flows.

```mermaid
flowchart TB
  classDef opt stroke-dasharray: 5 5

  subgraph inbound["Internet, people"]
    browser["Browser<br/>computer, phone or home-screen app"]
    sso["SSO provider of a demo app"]:::opt
  end

  subgraph vm["VM"]
    subgraph sys["System services"]
      haproxy["HAProxy<br/>public HTTPS listener<br/>sign-in, static /login, routing"]
      tokensync["aoe-sync-web-token.path"]
      certbot["snap.certbot.renew.timer"]
    end

    subgraph user["Workstation account, services and on-demand processes"]
      desk["desktop-server.service<br/>127.0.0.1:8090"]
      aoe["aoe-dashboard.service<br/>aoe serve, 127.0.0.1:8080"]
      gateway["demo-gateway.service<br/>127.0.0.1:8091"]:::opt
      filegw["file-gateway.service<br/>files.sock only"]:::opt
      transfers[("Transfers storage<br/>~/.local/share/remote-dev-desktop/transfers")]:::opt
      cleanup["Daily cleanup schedule<br/>file-gateway cleanup, e.g. cron"]:::opt
      files[("AoE records and event store,<br/>agent logs, code view registry,<br/>/proc and /sys")]
      agents["Agent sessions<br/>Claude Code, Codex, Kiro, Antigravity"]
      worker["AoE Channels worker"]:::opt
      rank["Claude CLI, optional DM search"]:::opt
      mcp["desktop-server mcp<br/>stdio, one per agent"]
      connector["Channels stdio connector"]:::opt
      apps["Demo apps<br/>127.0.0.1:port"]:::opt
    end
  end

  subgraph outbound["Internet, services the VM calls"]
    providers["Agents' model and quota services"]
    slack["Slack"]:::opt
    acme["Let's Encrypt and acme-dns"]
  end

  browser -->|"HTTPS, WebSocket"| haproxy
  browser -.->|"SSO sign-in"| sso
  haproxy -->|"/desktop, /code-view/, /desk-api/"| desk
  haproxy -->|"dashboard, AoE token added"| aoe
  haproxy -->|"/demo/ after sign-in,<br/>demo hosts"| gateway
  tokensync -.->|"AoE web token"| haproxy
  certbot -->|"new certificate, reload"| haproxy
  certbot -->|"ACME"| acme

  desk -->|"reads"| files
  desk -->|"demo.sock"| gateway
  desk -.->|"files.sock, /desk-api/transfers proxy"| filegw
  desk -->|"quota CLIs"| providers
  aoe -->|"starts"| agents
  aoe -->|"starts plugin"| worker
  worker -.->|"session list, storage and delivery"| aoe
  worker -.->|"query and candidate labels"| rank
  rank -.->|"ranking request"| providers
  agents -.->|"one-use DM reply via Unix socket"| worker
  desk -.->|"mode and activity, channels.json"| worker
  worker -.->|"Slack connection and timing, slack-status.json"| desk
  worker -.->|"dashboard replies and pending choices"| files
  agents -.->|"AoE MCP endpoint,<br/>Claude Code"| aoe
  agents -->|"stdio"| mcp
  agents -.->|"stdio, Codex and Kiro"| connector
  agents -->|"start"| apps
  agents -->|"HTTPS"| providers
  mcp -->|"reads, registers roots"| files
  mcp -->|"demo.sock"| gateway
  mcp -.->|"files.sock, /control/"| filegw
  worker -.->|"files.sock, /control/events"| filegw
  cleanup -.->|"files.sock, cleanup"| filegw
  filegw -.->|"reads, writes"| transfers
  connector -.->|"Unix socket"| worker
  gateway -->|"HTTP on loopback"| apps
  apps -.->|"token exchange"| sso
  worker -.->|"outbound WebSocket, HTTPS"| slack
```

## Boundaries

- **Public network.** Public web requests for the desktop and demos enter through HAProxy.
  The application backends listen on loopback or a Unix socket.
- **Accounts.** The system manager runs HAProxy and Certbot. On this VM the HAProxy
  worker drops privileges to the `haproxy` account. AoE, the agents, desktop-server, the demo
  gateway, the file gateway, demo apps and the AoE Channels worker all run as one workstation
  account, so they
  share its files and rights. Run only trusted agents under it.
- **Resources.** With the opt-in [resource protection](resource-protection.md), workloads run in
  `rddwork.slice` (Docker, kind), `background.slice` (AoE sessions), `app.slice` (tmux, demo
  backends) and `rddtests.slice`, on CPUs 0-14 and 16-30, sharing the memory the front and the OS
  do not reserve under overlapping ceilings, with systemd-oomd killing a workload cgroup when
  they run the machine short. AoE, desktop-server and
  the gateways run in `rddfront.slice` with protected memory and higher CPU and I/O weights,
  and HAProxy and ssh get protection too.
- **Outbound.** Agents call their model services. The quota CLIs that desktop-server
  runs reach their providers. Demo apps may call an SSO
  provider. The AoE Channels worker connects out to Slack. Certbot talks to Let's Encrypt and
  acme-dns.

| Listener | Process | Who connects |
| --- | --- | --- |
| public HTTPS | HAProxy | browsers |
| `127.0.0.1:8080` | `aoe serve` | HAProxy and local clients, including Claude Code's plugin MCP endpoint |
| `127.0.0.1:8090` | desktop-server | HAProxy |
| `127.0.0.1:8091` | demo gateway (optional) | HAProxy |
| `$XDG_RUNTIME_DIR/remote-dev-desktop/demo.sock` | demo gateway control API | desktop-server, `desktop-server mcp` |
| `$XDG_RUNTIME_DIR/remote-dev-desktop/files.sock`, mode 0600 | file gateway (optional), its only listener | desktop-server, `desktop-server mcp`, the AoE Channels worker, the cleanup command |
| `127.0.0.1:<port>` | a demo app | the demo gateway |
| a private socket under the temp directory | AoE Channels worker (optional) | the Channels stdio connector |
| `127.0.0.1:18443` | HAProxy test instance, only while an operator runs it | the operator |

## Components

### Browser, on a computer or a phone

A browser opens `/desktop`. The page has a top bar with Usage, File Workspaces, System,
Published Sites and File Transfers above the AoE dashboard, which runs in a same-origin
iframe. Code opens in a
panel over the dashboard. On a phone the top bar's controls move into **Menu**, and a large
Send button under the dashboard presses the dashboard's own send button once. A browser that
opens `/` goes to `/desktop`. Installed Windows apps keep the same toolbar. The dashboard
inside the frame, the Full screen button (`/?plain`) and other installed apps at launch
get the plain dashboard. All traffic goes to
HAProxy over HTTPS.

### HAProxy, sign-in and routing

HAProxy signs in one user from its userlist and sets a session cookie. Failed attempts are
rate-limited. `/login` is a static page that HAProxy serves from `/etc/haproxy/aoe/login.html`,
so sign-in works while desktop-server is down. `make install-web` renders that page. A request
without a session gets `401 Sign in at /login`.

| Path or host | Goes to |
| --- | --- |
| `/login` | the static page, from HAProxy itself |
| `/desktop`, `/code-view/`, `/desk-api/` | desktop-server, with AoE's token removed |
| `/demo/…` on the main host, after sign-in | the demo gateway, with `X-Desktop-Verified: 1`, without AoE's token or the desktop's cookies |
| `<label>.demo.<domain>` | the demo gateway, with none of the desktop's sign-in rules |
| everything else | the AoE dashboard, with AoE's bearer token added |

While desktop-server is down, `/desktop` falls back to the plain dashboard. With demo routing
on, HAProxy also refuses credentialed requests from a demo host to the main site, and
`/logout` clears the site's cookies with `Clear-Site-Data`. `haproxy/build-configs.py` adds
these rules to the live config and checks them rule by rule. The README's
[Deploy](../README.md#deploy) section shows how to build, test and install them.

### AoE and the agents

AoE runs as the user service `aoe-dashboard.service` (`aoe serve` on `127.0.0.1:8080`). Its
unit file is part of the host setup, outside this repository. AoE serves the dashboard and its
API, keeps session records in `profiles/*/sessions.json`, and keeps an event store for
structured-view sessions in `acp_events.db`, both next to its `config.toml`. Each agent session
is a process AoE starts under the same account. Agents call their model services directly.
They start their MCP servers over stdio when a session starts, and they may start web apps on
loopback for Published Sites.

### desktop-server

desktop-server is one Go binary, run as `desktop-server.service` on `127.0.0.1:8090`. It has
no login of its own, which is why it stays on loopback behind HAProxy. Its modules are
`desktop`, `usage`, `codeview`, `system`, `demos` and `transfers`, and `/desk-api/healthz`
lists them. It reads files on the machine and runs a few local programs (`git`, an embedded
`python3` helper and the agents' quota CLIs). It reaches the demo gateway only through the
gateway's control socket, and the file gateway only through `files.sock`.

### The `desktop-server mcp` helper

`desktop-server mcp <site>` is the same binary as a stdio MCP server, registered with AoE as
`desktop-code-view` by `scripts/register-code-view-mcp.py`. Each agent starts its own copy on
demand. It serves `code_view_link`, the Published Sites tools (`demo_publish`, `demo_list`,
`demo_unpublish`) and the [file tools](file-transfers.md#from-an-agent) (`file_*`). It finds
its AoE session from `AOE_INSTANCE_ID` or `AOE_ARTIFACT_DIR` and checks it against AoE's
records. It writes code view roots to the same registry the service reads, and it talks to the
demo gateway over the control socket and to the file gateway's `/control/` API over
`files.sock`. It opens no network port.

### Code view

The code view is read-only. The browser names a root by an opaque id and files by paths inside
it. desktop-server opens files through Go's `os.Root` and runs `git` against a throwaway Git
directory, so a checkout's hooks and filters never run. To find the worktrees a session used,
it reads AoE's event store read-only through the embedded `python3 -I -S` helper. The root
registry is `~/.local/state/desktop-server/code-view-roots.json`, mode 600. See
[Code view](../README.md#code-view).

### Usage

desktop-server reads each agent's local logs every minute and keeps hourly totals for 30 days
in memory. Every 20 minutes per account it runs the agent's own CLI for plan limits
(`claude -p /usage`, `kiro-cli chat --no-interactive /usage`, `agy usage --json`). Codex
limits come from its logs. After a restart desktop-server reads the logs again and shows plan
limits as pending until the first fetch. See
[Where the numbers come from](../README.md#where-the-numbers-come-from).

### System, the last 15 minutes

desktop-server samples CPU, memory, disk I/O, network and disk space every 5 seconds from
`/proc`, `/sys` and `statfs`. It keeps the last 15 minutes in memory, at most 182 samples, and
writes nothing to disk, so the charts start empty after a restart. Top processes are read only
on request, from `/proc/<pid>/stat` and the owner of `/proc/<pid>`. See
[System](../README.md#system).

### Demo gateway, demo apps and SSO

The demo gateway is an optional Go service, `demo-gateway.service`, on `127.0.0.1:8091`, with
its control socket at `$XDG_RUNTIME_DIR/remote-dev-desktop/demo.sock`. Only agents publish,
with `demo_publish`. The gateway checks that a listener of this user is on
`127.0.0.1:<port>`, and stores published sites in `publications.json` in its state directory.
The gateway restores a listener only when its boot ID, socket identity and current port
policy match. Otherwise the site stays offline until the app reconnects. Visitor sessions
and one-time grants stay in memory.

Opening a demo takes these steps.

1. The browser opens `https://<id>.demo.<domain>/` or, for a static environment,
   `https://<environment>.demo.<domain>/`. HAProxy sends demo hosts straight to the gateway.
2. Without a gateway session, the gateway sends the browser to the signed-in entry
   `https://<domain>/demo/<name>/<id>`, which HAProxy passes only after the desktop sign-in.
3. The gateway issues a one-time grant and sends the browser back to the demo host. There the
   grant becomes a session cookie for that host only.
4. The gateway proxies the request to the app on loopback. The app's own login, if it has one,
   runs as usual.

An app that signs in through SSO needs a fixed callback URL, so it is published with a static
environment. The SSO provider sends the browser back to
`https://<environment>.demo.<domain>/…`, and the app calls the provider itself for the token
exchange. Environment reservations are files under
`~/.local/state/remote-dev-desktop/demo-gateway/environments/`. Demo hosts also need wildcard
DNS and a wildcard certificate, set up in [haproxy/demo-setup.md](../haproxy/demo-setup.md).
See [Published Sites](../README.md#published-sites).

### File gateway (optional)

The file gateway is an optional Go service, `file-gateway.service`, installed with
`make install-file-gateway`. It has no network listener. Its only listener is the Unix socket
`$XDG_RUNTIME_DIR/remote-dev-desktop/files.sock` (mode 0600, in a 0700 directory), and it
refuses connections from other users. desktop-server proxies the browser's
`/desk-api/transfers` calls to it, and the agents' file tools reach its `/control/` API on the
same socket. It keeps transfers and their records in
`~/.local/share/remote-dev-desktop/transfers`. The browser's own uploads go to sessionless
shared folders under its `inbox/`, which no agent is told about. It adds no port and needs no HAProxy change,
since `/desk-api/` already goes to desktop-server behind the sign-in.

The gateway does not clean up on its own. A daily schedule outside the repository, such as a
user crontab entry, runs `file-gateway cleanup`, which asks the running gateway over the socket
to remove expired transfers and leftovers. See [File Transfers](file-transfers.md).

### AoE Channels (optional)

AoE Channels is a separate AoE plugin that lets an agent session ask a question in a Slack
thread. Its worker is a process that `aoe serve` starts, so it runs inside
`aoe-dashboard.service`. It keeps an outbound connection to Slack and adds no public listener,
no systemd unit and no HAProxy rule.

In a personal Slack DM, the worker handles list and search commands using AoE's `sessions.list`.
For an indirect search, an optional short-lived Claude CLI process ranks numbered session
labels. The worker checks returned numbers against the candidate list. Only a user selection
opens a thread. Picking the same session again keeps the previous thread usable. Both share
the same agent history and execution queue. See [the routing sequence](https://github.com/wu-sheng/aoe-plugin-channels/blob/main/ARCHITECTURE.md).

A selection creates a Slack thread. The worker saves the thread, destination, member and
session IDs in AoE plugin storage. It checks the session again before delivering a message
with `sessions.message.send`. The agent gets a reference to that exact thread for answers
and clarifications. If the host agent lacks the MCP reply tool, it can send one answer with a local command
provided in the prompt. The command uses a private Unix socket in the same worker and
a one-use key for that specific reply. The key expires within an hour or on worker restart.
The desktop supplies activity and delivery mode to the plugin.

The desktop shares the mode and activity of all desktop tabs with the plugin through
`~/.local/state/remote-dev-desktop/channels.json`. Only the workstation account can read
this file by default. The server replaces it atomically. It contains the selected mode,
whether any desktop tab is online, the time of the last explicit interaction and a freshness
timestamp. The `autoLeave` flag tells a compatible plugin to forward questions after the
last web interaction ages out. The file contains no messages or Slack credentials.

The plugin publishes `slack-status.json` in the same directory. It supplies the connection
flag, worker process ID and timestamp. Starting with version 0.6.0, it can include the web
and Slack activity windows, the most recent native dashboard input time and the most recent
Slack input time. The desktop accepts a positive status
from a live worker for 30 seconds. While connected, the worker refreshes it every ten
seconds. With no valid report, the desktop hides the Slack controls and refuses manual mode changes.
Explicit dashboard input still returns Leaving to Auto while Slack is disconnected. The desktop API adds an optional `autoInMs` duration to the mode, revision and connection flag. It keeps raw activity times private.

An open tab sends passive heartbeats even while reading or switching sessions. Only trusted
agent input in the dashboard frame or a send action on the phone toolbar marks a heartbeat
active. The page checks control types and their location in the composer or question card.
It sends no field values or keystrokes.

The worker and desktop both use the later of the desktop input and native dashboard prompt
times. A newer Slack message inside its own window takes priority. Zero means Slack delivery is
immediate. For an open tab without input history or an older plugin, the desktop omits the
duration. The browser counts down between heartbeat responses without sending extra requests or
changing the selected mode. The worker remains responsible for checking answers and sending messages.

With adaptive delivery enabled, the worker checks `channels.json` and reads event metadata from
AoE’s local SQLite database. It uses the session and request IDs to match native questions
and approvals to their resolutions. The worker sends reminders and handles Slack threads
even when the browser is closed. See [Auto and Leaving](aoe-channels.md#auto-and-leaving).

With [personal DM replies](aoe-channels.md#answer-native-requests-in-a-personal-dm) enabled,
the worker reads a due request’s details and posts a Slack card. Button clicks arrive over
the same Socket Mode connection as thread replies. The worker verifies the member, message
and pending request, then submits the decision to AoE over loopback using the daemon’s private
`serve.token`. AoE consumes the same single-use request ID as the web dashboard. This path
runs entirely in the plugin and AoE, even if the browser is closed.

From v0.8.0, where the file gateway is installed, the worker polls its `GET /control/events`
over `files.sock`. It tells the requesting session when the user completes an agent's upload
or download request and sends Slack reminders for requests still waiting. Events carry ids,
kinds and status only, never titles, file names or paths. See
[Notifications in Slack](file-transfers.md#notifications-in-slack).

## Boot and lifecycles

`loginctl enable-linger "$USER"` starts the workstation user's service manager at boot, and
with it every enabled user service. Nobody needs to log in.

| Unit or process | Manager | What starts it | Restarts and state |
| --- | --- | --- | --- |
| `haproxy.service` | system | boot | Reload it after a config change with `sudo systemctl reload haproxy`. |
| `aoe-sync-web-token.path` | system | boot | Keeps HAProxy's copy of AoE's web token current (see below). |
| `snap.certbot.renew.timer` | system | boot | Runs Certbot's renewals (see below). |
| `aoe-dashboard.service` | user | boot | `systemctl --user restart aoe-dashboard.service` restarts AoE and its plugin workers. |
| agent sessions | AoE | the user, from the dashboard | Each session starts its own MCP servers. A session started before `make install` keeps the old tools until it restarts. |
| `desktop-server.service` | user | boot | `Restart=always`. `make install` restarts it. Usage and System history are rebuilt in memory, and the code view registry stays on disk. |
| `demo-gateway.service` (optional) | user | boot | `Restart=always`. A restart keeps publications and reservations and ends visitor sessions. `make install` leaves it running. |
| `file-gateway.service` (optional) | user | boot | `Restart=always`. A restart keeps stored transfers and cuts off transfers in progress. `make install` leaves it running. |
| `file-gateway cleanup` (optional) | the operator's schedule, e.g. cron | once a day | Not installed by the repository. It exits non-zero while the gateway is down. |
| demo apps | none | the agent | Use a user service for persistent apps. Reconnect a restarted app to its existing link. |
| AoE Channels worker (optional) | AoE | `aoe serve`, while the plugin is enabled | Restarts with AoE. Running Codex and Kiro sessions then need a restart to get their tools back. |
| `rddtests.slice` | user | `make install-test-slice` | Caps test jobs from `scripts/bounded` at 2 GiB each and 12 GiB in all. It runs no service. |

### Token sync

HAProxy adds AoE's bearer token, from `/etc/haproxy/aoe/bootstrap.map`, to the requests it
sends to the dashboard. It removes the token from requests to desktop-server and to the
`/demo/` path. The system unit `aoe-sync-web-token.path` keeps that map in step with AoE's web
token. Like AoE's own unit, it is part of the host setup, outside this repository.

### Certificate renewal

Certbot's `snap.certbot.renew.timer` renews the site's certificates. On a host that serves
demos, it also renews the wildcard demo certificate through DNS-01 with two hooks from
`deploy/`. `aoe-demos-auth` answers the challenge through acme-dns, and `52-aoe-haproxy-demos`
installs the new certificate for HAProxy, checks the config and reloads HAProxy. See
[deploy/demo-renewal.md](../deploy/demo-renewal.md).

## Verify

```sh
scripts/check-boot.sh
curl -fsS http://127.0.0.1:8090/desk-api/healthz
curl -fsS http://127.0.0.1:8091/healthz    # only where the demo gateway is installed
curl -fsS --unix-socket "$XDG_RUNTIME_DIR/remote-dev-desktop/files.sock" \
  http://file-gateway/healthz              # only where the file gateway is installed
```

`scripts/check-boot.sh` is read-only. It checks lingering, `aoe-dashboard.service`,
`desktop-server.service`, `haproxy.service`, `aoe-sync-web-token.path` and
`snap.certbot.renew.timer`, plus each of the demo and file gateways and its `/healthz` where
that gateway is installed. It does not check the file gateway's cleanup schedule (see
[Expiry, revocation and cleanup](file-transfers.md#expiry-revocation-and-cleanup)), AoE
Channels or Slack. The Channels steps are in
[AoE Channels](aoe-channels.md#verify).
