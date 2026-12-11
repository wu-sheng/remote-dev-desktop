# Remote Development Desktop

A small web desktop for an AI agent workstation: a remote VM that runs coding agents
(Claude Code, Codex, Kiro, Antigravity) under [Agent of Empires](https://github.com/agent-of-empires/agent-of-empires)
(aoe). It puts a sign-in page in front of the aoe web dashboard, wraps the dashboard in a
desktop frame, and gives that frame a top bar fed by a platform server. The platform's first
feature is usage: the token, credit and plan-limit usage of every agent account aoe has
registered on the machine, in one call.

```
browser ──https──▶ HAProxy ─┬─ /login              sign-in page (static, served by HAProxy)
                   (login,  ├─ /desktop, /desk-api/ ─▶ desktop-server  127.0.0.1:8090
                   session  └─ everything else      ─▶ aoe dashboard   127.0.0.1:8080
                   cookie)
```

- **HAProxy** does all the authentication: one user in a userlist, a session cookie after
  sign-in, rate-limited failed attempts. Nothing behind it is reachable without a session.
- **`/login`** is a static page HAProxy serves itself, so signing in works even when
  desktop-server is down.
- **`/desktop`** is the desktop frame: a top bar (usage, connection, full screen, log out)
  above the dashboard in a same-origin iframe. desktop-server serves it. If desktop-server is
  down, HAProxy sends `/desktop` to the plain dashboard instead. A browser that opens the
  site's root (`/`) itself is sent to `/desktop`; the dashboard in the frame, the "Full screen"
  button (`/?plain`) and the installed home-screen app (which the desktop page marks with a
  `desk_plain` cookie) get the plain dashboard. The desktop page links the dashboard's web app
  manifest, so the app can be installed from it too. Each account's usage pill shows
  its most-used weekly limit (green under 70%, yellow to 90%, red above), or for Kiro its
  monthly credits; 5-hour session limits are in the usage panel.
- **desktop-server** is the platform: one Go binary on loopback, standard library only. Each
  feature is a module that registers its own handlers; API calls live under `/desk-api/`.

## Layout

```
cmd/desktop-server/     the platform server (flags, wiring, graceful shutdown)
internal/platform/      Module interface, /desk-api/healthz, JSON helpers
internal/desktop/       module: serves the /desktop page
internal/usage/         module: agent account discovery, log readers, quota CLIs, /desk-api/usage
web/                    desktop.html and login.html, embedded in the binary; login.html is rendered
                        for HAProxy at install
haproxy/                build-configs.py: adds the desktop and platform rules to the live config
deploy/                 systemd user unit for desktop-server
```

## API

All calls need a signed-in session (HAProxy returns 401 otherwise).

| Call | What it does |
| --- | --- |
| `GET /desk-api/healthz` | `{"ok":true,"modules":["desktop","usage"]}` |
| `GET /desk-api/usage` | the latest usage report for every account (below) |
| `POST /desk-api/usage/refresh` | asks for fresh plan limits now, except those fetched under a minute ago; `202 {"refreshing":["claude", …]}` |

`GET /desk-api/usage` returns `{"generated_at": …, "watch": {"models": […], "efforts": […]},
"schedule": {"logs_seconds": 60, "limits_seconds": 1200}, "accounts": [Account…]}`. Each account:

```jsonc
{
  "id": "codex", "agent": "codex", "tool": "codex",   // tool is the aoe tool name
  "label": "Codex · Pro", "detail": "",               // detail: organization or account hint
  "quota": {                                          // the provider's plan limits
    "source": "codex session logs", "fetched_at": "…", "as_of": "…",
    "plan": "pro", "credits": "62500",
    "windows": [{"name": "week", "headline": true, "used_percent": 99, "resets_at": "…"}],
    "note": "…", "error": "…"                         // when there is nothing to show, or a fetch failed
  },
  "usage": {                                          // what this machine recorded locally
    "unit": "tokens",                                 // or "credits" (Kiro)
    "windows": {"5h": Totals, "24h": Totals, "7d": Totals, "30d": Totals},
    "models_7d": [{"model": "…", …Totals}],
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

The desktop's usage panel lists, per account, the aoe sessions that used it (count first), each
with the models and effort levels it used, and opens one in the dashboard on click; runs outside
aoe are summed up in one line. On wide screens (1200 px and up) the panel opens centered under
the top bar with the accounts in two columns; narrower, it drops down under the usage button.

### Watched models and efforts

Some models and effort levels are for specific demand only. desktop-server flags every session
that used one in the last 15 minutes (`watched`); the desktop lists those sessions at the top of
the usage panel, shows the watched models and efforts in orange in every session's list, and
rings the usage button in orange while there are any. The watch list is
set by flags: `--watch-models` takes glob patterns over model ids, matched case-insensitively
with `.` and `-` alike (default `*fable-5*`: Fable 5, 5.1 and 5.2), and `--watch-efforts` takes
effort levels (default `ultra`). Claude Code records the effort on each transcript line and Codex
in each turn's context; Kiro records none.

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
From the login files only the plan, rate-limit tier and organization name are decoded; tokens
are never decoded, kept or sent.

## Build and test

Needs Go (see `go.mod`); no other dependencies.

```sh
make            # vet, gofmt check, tests with -race, build bin/desktop-server
```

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

To add the desktop and platform rules to the live HAProxy config, build a candidate and a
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
pass. It is idempotent: running it on
its own output changes nothing. The test instance listens on loopback only and has its own
session cookie (`aoe_test_sess`) and secret, so it neither accepts nor hands out the live
session; it still proxies to the real aoe and desktop-server.

## Security notes

- desktop-server has no authentication of its own. Keep it on loopback; HAProxy is the only
  way in, and it strips the bearer token it injects for aoe before proxying to the platform.
- The desktop page cannot be framed (`X-Frame-Options: DENY`, `frame-ancestors 'none'`). aoe's
  own headers are relaxed to same-origin framing only, so the desktop can embed it and other
  sites still cannot.
- The page builds all content with `textContent`; nothing from the API is parsed as HTML.

## License

[Apache License 2.0](LICENSE)
