# Demo gateway: HAProxy setup

This is the operator guide for the opt-in demo gateway: a separate service that serves
published demos next to the desktop, under `*.demo.<domain>` and under the main site's
`/demo/` path. The desktop, the dashboard and the sign-in page are untouched unless you turn
demos on; the gateway itself (the Go service, its systemd unit and the desktop/UI pieces) is a
separate component. This page covers only the HAProxy routing and the bits of `make` and the
boot check that go with it.

What the gateway is: a user service on `127.0.0.1:8091` that answers `GET /healthz`. HAProxy
is still the only thing exposed; the gateway stays on loopback like desktop-server.

## What `--demos` adds to the config

The builder (`haproxy/build-configs.py`) grows one opt-in flag, `--demos`. Without it the
output is exactly what it was, byte for byte; the old command and the old deployment are
unchanged. With it, on top of the desktop, code view and platform rules, the candidate gains:

- **A wildcard certificate.** The frontend `bind` serves `/etc/haproxy/aoe/demos.pem` by SNI
  alongside the site certificate, so `*.demo.<domain>` terminates TLS on the same listener.
- **Demo hosts.** The host allowlist also admits one DNS label under `demo.<domain>`
  (`<label>.demo.<domain>`: lowercase letters, digits and hyphens, no extra dots). Every
  request to such a host goes straight to the gateway. None of the desktop's sign-in rules run
  for it, it never falls back to the dashboard, and the desktop's login page, session cookie
  and AoE token never reach it. The demo app does its own host-scoped auth, bootstrapped by a
  one-time redirect from the main site, and keeps its own `Host`, `Authorization`, `Cookie`,
  `Set-Cookie` and `WWW-Authenticate` end to end — the gateway backend does no header surgery.
- **The main-site `/demo` path.** `https://<domain>/demo` and `/demo/NAME[/ID]` keep the full
  desktop sign-in: the existing `http-request` rules run first, so an unauthenticated request
  still gets the `401 Sign in at /login`. Only once signed in does the request go to the
  gateway, with `X-Desktop-Verified: 1` set by the proxy (any inbound copy is stripped first,
  so a client cannot forge it) and with the AoE token and every desktop cookie removed.
- **Service-worker navigations.** AoE's service worker re-fetches a top-level page load with
  `fetch(event.request)`, which Chromium sends as `Sec-Fetch-Mode: navigate` with
  `Sec-Fetch-Dest: empty`, and the gateway refused it (`403`). On a signed-in main-site `GET`
  of `/demo…` carrying exactly one of each with those values, the proxy sets
  `Sec-Fetch-Dest: document`, right after `X-Desktop-Verified`. Nothing else is rewritten, and
  never on a demo host, so unmodified script requests, iframes and prefetches keep their
  metadata and never receive grants. Running the builder with `--demos` on an existing demo
  config adds the rule. It rejects a changed, duplicated or misplaced rule. To
  test, open `/demo/<name>/<id>` in Chromium with the dashboard's service worker active,
  through the loopback test instance, and confirm the app opens.
- **Cross-origin defense.** A credentialed request a demo page aims at the main site — `fetch`
  or a WebSocket, both carry `Origin` — is denied `403` when its `Origin` is a demo subdomain.
  Demo subdomains and the main site share a registrable domain, so the browser would otherwise
  attach the main site's cookies to such a request; this rule stops a demo from riding the
  desktop session. Same-origin desktop requests are unaffected.
- **Logout clears demo cookies.** The main-site `/logout` response adds
  `Clear-Site-Data: "cookies"` (its existing session-cookie removal is kept). In browsers that
  honour it, an explicit desktop logout clears the cookies for this whole site — the main
  domain and its demo subdomains alike — so signing out of the desktop also signs out of the
  demos. Only `/logout` on the main host gets the header; no other path changes.

Every desktop rule in the live frontend — the sign-in and HTTP basic-auth check, the
rate-limit counters, the login, session and logout pages, the `next` redirect, the inbound
`Authorization` deletion and the bearer injection, and the response that issues the session
cookie — is scoped to the main host, so none of them run for a demo host. A demo app's own
`Authorization`, basic-auth challenge (`WWW-Authenticate`) and `Set-Cookie` therefore pass
through untouched, and a demo's repeated auth never trips the desktop's failure-rate limiter.

The demo rules are idempotent: running the builder on its own `--demos` output changes
nothing, exactly as the non-demo build already guarantees.

## One-time preparation

Demo hosts need wildcard DNS and a wildcard certificate before the routing is any use:

1. **Wildcard DNS.** Point `*.demo.<domain>` at the same address as `<domain>`.
2. **Wildcard certificate and its renewal.** Let's Encrypt validates a wildcard name by DNS-01
   only, so the certificate needs a fresh DNS challenge at every renewal, not just the first
   issuance. The repository automates this: `deploy/demo-renewal.md` is the operator guide for
   the Certbot `aoe-demos` certificate, its acme-dns manual-auth hook (`deploy/aoe-demos-auth`,
   which answers each challenge without editing the main DNS zone) and the deploy hook
   (`deploy/52-aoe-haproxy-demos`). Follow that guide for issuance and renewal.

   The deploy hook is what installs each renewed certificate for HAProxy: with `umask 077` it
   stages `fullchain.pem` + `privkey.pem`, checks with `openssl x509 -checkhost` that the
   certificate covers a name under the wildcard, renames it over `/etc/haproxy/aoe/demos.pem`
   (root, mode 600), runs `haproxy -c -q -f /etc/haproxy/haproxy.cfg`, and reloads HAProxy
   gracefully (restoring the previous file if the check fails). It only handles *deployment* of
   an already-issued certificate; obtaining or renewing the certificate is the auth hook's job,
   and manual DNS validation means each renewal still needs that fresh challenge. HAProxy's
   config must already load `demos.pem` (build and install the `--demos` routing below) for the
   hook's check to cover it.

Install the gateway service (the Go binary and its enabled user unit) from the checkout once
its component is merged:

```sh
make install-demo-gateway   # bin + enabled user service on 127.0.0.1:8091, then (re)start it
```

This is deliberately separate from `make install`: deploying the desktop never restarts a
running demo, and a host that serves no demos never installs the gateway. Lingering
(`loginctl enable-linger $USER`) starts it at boot like the other user services.

Static environments (`demo_publish` with `environment`, served at
`<environment>.demo.<domain>`; see the README's Published Sites) need nothing more here: the
host allowlist, DNS name and certificate already admit any one label under `demo.<domain>`,
and the gateway alone decides which labels it serves. It keeps their reservations in
`~/.local/state/remote-dev-desktop/demo-gateway/environments/` (`--state-dir` moves it); a
reinstall or restart keeps them.

## Building and installing the routing

Build a candidate and a throwaway test instance exactly as for any other routing change (see
the repository README), adding `--demos`. The build directory is private: its files hold the
password hash and session secrets.

```sh
(umask 077; mkdir -p haproxy/build && chmod 700 haproxy/build &&
  openssl rand -hex 12 > haproxy/build/.testpass && chmod 600 haproxy/build/.testpass)
hash=$(openssl passwd -6 -stdin < haproxy/build/.testpass)       # throwaway test password
sudo cat /etc/haproxy/haproxy.cfg | python3 -I haproxy/build-configs.py haproxy/build "$hash" --demos

# Try the test instance on loopback (it serves demo hosts too, by Host header).
sudo haproxy -f haproxy/build/haproxy.cfg.test -db               # https://<domain>:18443

# Install only if the candidate passes HAProxy's own check.
sudo haproxy -c -f haproxy/build/haproxy.cfg.candidate &&
  sudo cp -p /etc/haproxy/haproxy.cfg /etc/haproxy/haproxy.cfg.bak-$(date +%Y%m%d%H%M%S) &&
  sudo install -m 600 -o root -g root haproxy/build/haproxy.cfg.candidate /etc/haproxy/haproxy.cfg &&
  sudo systemctl reload haproxy
```

The builder checks both results rule by rule and writes nothing unless both pass, including the
demo additions: the demo host ACL, the widened allowlist, every desktop rule scoped to the main
host (request rules with `!demo_host`, response rules with a request-phase `txn.on_demo` flag),
the logout `Clear-Site-Data`, the stripped and re-set verification header, the token and cookie
scrubbing on `/demo`, the cross-origin denial, the gateway backend on `127.0.0.1:8091` with its
`/healthz` check, and the wildcard certificate on the bind. The test instance listens on
loopback only with its own throwaway session, and keeps demo routing with its Host rewrite
scoped to the main host so a demo host still resolves to the gateway.

The candidate references `/etc/haproxy/aoe/demos.pem`; if it is missing, `haproxy -c` fails on
the bind. Install the certificate first (see [one-time preparation](#one-time-preparation)).

## Verifying

- **The config builder** (string checks plus, where HAProxy is installed, a real
  `haproxy -c` of both generated configs):

  ```sh
  scripts/bounded python3 -m unittest discover -s haproxy -p 'test_*.py'
  ```

- **Boot** once the gateway is installed:

  ```sh
  scripts/check-boot.sh
  ```

  The check verifies the demo gateway only where its unit is installed — it confirms the unit
  is enabled and active and that `127.0.0.1:8091/healthz` answers. On a host that serves no
  demos it prints that the gateway is not installed and still passes, so the opt-in never
  breaks the ordinary boot audit.

## Rolling back

Demos are an addition. To stop serving them, reload the backup config saved above (or build a
candidate without `--demos`) and `systemctl --user disable --now demo-gateway.service`. The
desktop, the dashboard and the sign-in page are unchanged either way.
