#!/usr/bin/env python3
"""Build the HAProxy configs for the login page, the desktop frame, the code view and the platform.

Usage: sudo cat /etc/haproxy/haproxy.cfg | python3 -I build-configs.py <out-dir> <test-password-hash> [--demos] [--memory-review]

Reads the live config on stdin and writes to <out-dir> (created private, files mode 600:
they hold the password hash and session secrets):
  haproxy.cfg.candidate  the live config with the desktop, code view and platform rules added
                         (idempotent: running it on its own output changes nothing)
  haproxy.cfg.test       the same frontend on 127.0.0.1:18443 only, with a throwaway
                         password, its own session cookie and secret (test-*.map), the
                         login page from ../web (test-login.html, untitled: no owner's
                         name), and Host (and the test Origin) rewritten
                         to the live domain, the first name in the host allowlist, so aoe
                         accepts the test port; it proxies to the same aoe and
                         desktop-server as the live config

--memory-review enables the two signed-in review requests on a separate socket
inside HAProxy's /var/lib/haproxy chroot. The test instance cannot approve changes.

--demos is an opt-in that adds routing for the demo gateway (a separate service on
127.0.0.1:8091, see haproxy/demo-setup.md). Without it the output is exactly what it was.
With it, on top of everything above:
  * the frontend bind also serves the demos wildcard certificate /etc/haproxy/aoe/demos.pem,
    and the host allowlist admits one DNS label under demo.<domain> (<label>.demo.<domain>);
  * a demo host (<label>.demo.<domain>) sends every request to the gateway, which runs the
    demo app's own auth; the desktop's login, session cookie, token and verification header
    never reach it, and it never falls back to the dashboard;
  * on the main site the existing sign-in runs first for /demo and /demo/..., then the
    authenticated request goes to the gateway with X-Desktop-Verified: 1 (set only here,
    after any inbound copy is stripped) and without the AoE token or desktop cookies;
  * a credentialed cross-origin request a demo page aims at the main site (fetch or
    WebSocket) is denied, so a demo subdomain cannot ride the desktop session.
The demo rules are idempotent too, and the test instance carries them with its host rewrite
scoped to the main host so demo routing still resolves.

Both results are checked rule by rule before anything is written; the script stops with
an error rather than emit a config whose routing or headers are not the intended ones.
"""
import os
import pathlib
import re
import secrets
import shlex
import sys

os.umask(0o077)
argv = sys.argv[1:]
demos = False
review = False
positional = []
for arg in argv:
    if arg == "--demos":
        demos = True
    elif arg == "--memory-review":
        review = True
    elif arg.startswith("--"):
        sys.exit(f"build-configs: unknown option {arg}")
    else:
        positional.append(arg)
if len(positional) != 2:
    sys.exit("usage: build-configs.py <out-dir> <test-password-hash> [--demos] [--memory-review]")
out = pathlib.Path(positional[0])
if out.is_symlink():
    sys.exit(f"build-configs: {out} is a symlink; give a real directory")
out.mkdir(mode=0o700, parents=True, exist_ok=True)
out.chmod(0o700)  # an existing directory keeps its own mode otherwise
test_hash = positional[1]
here = pathlib.Path(__file__).resolve().parent
s = sys.stdin.read()


def once(text, old, new):
    if new in text:
        return text
    assert text.count(old) == 1, f"expected exactly one match for: {old[:70]!r}"
    return text.replace(old, new)


def sections(text):
    """Map each section header ("frontend aoe_https") to its active lines, comments dropped."""
    secs, cur = {}, None
    for line in text.splitlines():
        if line and not line[0].isspace() and not line.startswith("#"):
            cur = line.split("#")[0].strip()
            assert cur not in secs, f"duplicate section: {cur}"
            secs[cur] = []
        elif cur is not None and line.strip() and not line.strip().startswith("#"):
            secs[cur].append(line.strip())
    return secs


def words(line):
    """A config line as the words HAProxy reads: quotes and escapes resolved, comment dropped."""
    try:
        return " ".join(shlex.split(line, comments=True))
    except ValueError:  # unbalanced quotes: HAProxy rejects the line, and the test below runs it
        return line


def check(cond, what):
    if not cond:
        sys.exit(f"build-configs: refusing to write: {what}")


def write_private(path, text):
    """Write a file only its owner can read, an existing one included, symlinks refused."""
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "w") as f:
        os.fchmod(fd, 0o600)  # before any content: O_CREAT's mode does not apply to an existing file
        f.write(text)


def main_domain(text):
    """The site's domain: the first real name in the frontend's host allowlist."""
    allow = re.search(r"(?m)^    http-request deny unless \{ hdr\(host\) -i ([^}]*)\}", text)
    check(allow, "host allowlist not found")
    domain = next((h for h in allow.group(1).split() if ":" not in h and not re.fullmatch(r"[0-9.]+", h)), None)
    check(domain, "no domain name in the host allowlist")
    return domain


# A desktop logout clears this site's cookies in browsers that honour Clear-Site-Data; the
# site covers its demo subdomains, so their cookies go too. The value is a quoted string per
# the spec, so the header reads: Clear-Site-Data: "cookies".
CLEAR_SITE_DATA = 'hdr Clear-Site-Data "\\"cookies\\""'

# Frontend rules that stay on every host, demo hosts included: the host allowlist (it admits
# demo hosts with "|| demo_host" instead of being scoped off), the source tracking the rate
# limiter needs, the forwarded-for/proto headers the gateway also wants, and the response token
# scrub. Every other http-request/http-response rule in the frontend is desktop-specific and is
# scoped to the main host, so no sign-in, basic-auth check, rate-limit counter, login/logout
# page, cookie issuing or token injection ever runs for a demo host.
DEMO_SAFE_RULES = (
    "http-request deny unless { hdr(host)",
    "http-request track-sc0",
    "http-request set-header X-Forwarded-For",
    "http-request set-header X-Forwarded-Proto",
    "http-response del-header X-Aoe-Token",
)


def frontend_region(text):
    """The span [start, end) of the frontend section, so only its rules are rewritten."""
    m = re.search(r"(?m)^frontend\s+\S+.*$", text)
    check(m, "frontend section not found")
    rest = text[m.end():]
    nxt = re.search(r"(?m)^(?:frontend|backend|listen|defaults|global|userlist|peers|"
                    r"resolvers|mailers|cache|ring|program|http-errors|fcgi-app)\b", rest)
    return m.start(), (m.end() + nxt.start() if nxt else len(text))


def scope_to_main_host(block):
    """Scope every desktop http-request/http-response rule in the frontend block to the main
    host. Request rules are scoped with the demo_host ACL; response rules with the request-phase
    'txn.on_demo' flag, because the host header is a request sample a response rule cannot read
    (HAProxy would warn that a host ACL never matches there). The guard is combined with the
    rule's own condition so it is never partial:
      * 'if <cond>' with no OR -> ' <cond> !<flag>' (an AND; valid because <cond> is AND-only);
      * 'unless <cond>'        -> ' <cond> || <flag>' (run unless the cond or a demo host);
      * no condition           -> ' if !<flag>'.
    A rule whose 'if' condition already contains '||' is refused rather than scoped with a
    trailing term that OR-precedence would bind to the last operand only (a partial guard).
    Safe rules (DEMO_SAFE_RULES) and already-scoped rules are left untouched. No rule shapes are
    assumed, so this covers the basic-auth check, rate-limit counters, login/session/logout
    pages, the next redirect, authorization deletion, token injection and cookie issuing alike."""
    out = []
    for line in block.split("\n"):
        s = line.strip()
        indent = line[:len(line) - len(line.lstrip())]
        is_req = s.startswith("http-request ")
        is_res = s.startswith("http-response ")
        already = "!demo_host" in s or "|| demo_host" in s or "txn.on_demo" in s
        if (is_req or is_res) and not s.startswith(DEMO_SAFE_RULES) and not already:
            flag = "demo_host" if is_req else "{ var(txn.on_demo) -m bool }"
            if " unless " in s:
                line = indent + s + f" || {flag}"
            elif " if " in s:
                check("||" not in s, f"cannot scope a rule with an OR condition to the main host: {s}")
                line = indent + s + f" !{flag}"
            else:
                line = indent + s + f" if !{flag}"
        out.append(line)
    return "\n".join(out)


VERIFIED_RULE = "    http-request set-header X-Desktop-Verified 1 if !demo_host demo_path\n"
# aoe's service worker re-fetches a top-level navigation with fetch(event.request), which
# Chromium sends as Sec-Fetch-Mode navigate with Sec-Fetch-Dest empty; the gateway grants only
# document navigations. Only that exact single-valued pair, on signed-in main-site /demo GETs,
# becomes "document"; every other request keeps its metadata, demo hosts included.
NAV_RULE = ("    http-request set-header Sec-Fetch-Dest document if !demo_host demo_path METH_GET "
            "{ req.hdr_cnt(sec-fetch-mode) eq 1 } { req.hdr(sec-fetch-mode) -m str navigate } "
            "{ req.hdr_cnt(sec-fetch-dest) eq 1 } { req.hdr(sec-fetch-dest) -m str empty }\n")


def add_nav_rule(text):
    """Put NAV_RULE right after the verification header; idempotent."""
    if NAV_RULE in text:
        return text
    check(text.count(VERIFIED_RULE) == 1, "expected exactly one X-Desktop-Verified rule to anchor the navigation rule")
    return text.replace(VERIFIED_RULE, VERIFIED_RULE + NAV_RULE, 1)


def add_demos(text):
    """Add the demo gateway routing (opt-in). Idempotent: once the gateway backend is present
    the block is left as it is, apart from adding the navigation rule if it is missing. The main
    site keeps every existing rule; demo hosts and the main-site /demo path reach the gateway,
    and the desktop's credentials never leak to it."""
    if "\nbackend demo_gateway\n" in text:
        return add_nav_rule(text)
    domain = main_domain(text)
    dom_re = ("demo." + domain).replace(".", r"\.")          # one DNS label under demo.<domain>
    label = r"[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?"
    host_pat = f"^{label}\\.{dom_re}(:[0-9]+)?$"
    origin_pat = f"^https://{label}\\.{dom_re}(:[0-9]+)?$"

    # 1. The demos wildcard certificate, served by SNI alongside the site certificate.
    text, n = re.subn(r"(?m)^(    bind\s+\S+\s+ssl\s+crt\s+\S+)(.*)$",
                      lambda m: m.group(0) if "/etc/haproxy/aoe/demos.pem" in m.group(0)
                      else m.group(1) + " crt /etc/haproxy/aoe/demos.pem" + m.group(2), text, count=1)
    check(n == 1, "frontend bind line not found")

    # 2. Demo ACLs (defined before the allowlist deny that references demo_host), and the host
    #    allowlist widened to admit the demo hosts (its "|| demo_host" is an OR: allow when the
    #    host is in the list or is a demo host).
    allow = re.search(r"(?m)^    http-request deny unless \{ hdr\(host\) -i [^}]*\}.*$", text)
    check(allow, "host allowlist not found")
    deny_line = allow.group(0)
    new_deny = deny_line if "|| demo_host" in deny_line else deny_line + " || demo_host"
    text = text.replace(deny_line + "\n",
                        f"    acl demo_host hdr(host) -m reg -i {host_pat}\n"
                        f"    acl demo_origin req.hdr(origin) -m reg -i {origin_pat}\n"
                        "    acl demo_path path /demo\n"
                        "    acl demo_path path_beg /demo/\n"
                        f"{new_deny}\n", 1)

    # 3. Scope every desktop rule in the frontend to the main host.
    start, end = frontend_region(text)
    text = text[:start] + scope_to_main_host(text[start:end]) + text[end:]

    # 4. Right after the allowlist: drop any inbound verification header (so only the proxy can
    #    set it below), record a demo host in a variable the response rules can read, and deny a
    #    demo page's credentialed cross-origin request to the main site (fetch or WebSocket both
    #    carry Origin), so a demo subdomain cannot ride the desktop session.
    text = text.replace(new_deny + "\n",
                        new_deny + "\n"
                        "    http-request del-header X-Desktop-Verified\n"
                        "    http-request set-var(txn.on_demo) int(1) if demo_host\n"
                        "    http-request deny if !demo_host demo_origin\n", 1)

    # 5. A desktop logout also tells the browser to clear this site's cookies, which covers the
    #    demo subdomains; the rule's existing cookie removal is kept. Only when a logout exists.
    logout = re.search(r'(?m)^(    http-request return status 302 .*?)( if \{ path /logout \}.*)$', text)
    if logout:
        text = text.replace(logout.group(0), logout.group(1) + f" {CLEAR_SITE_DATA}" + logout.group(2), 1)

    # 6. The main-site /demo path: vouch for the signed-in user with a header only the proxy
    #    sets, and drop the AoE token and the desktop cookies before the gateway sees them.
    bearer = re.search(r'(?m)^    http-request set-header Authorization .* !demo_host$', text)
    check(bearer, "token-injection rule not found after scoping")
    text = text.replace(bearer.group(0) + "\n", bearer.group(0) + "\n"
                        "    http-request del-header Authorization if !demo_host demo_path\n"
                        "    http-request del-header Cookie if !demo_host demo_path\n"
                        + VERIFIED_RULE + NAV_RULE, 1)

    # 7. Route demo hosts and the main-site /demo path to the gateway, before the desktop and the
    #    dashboard; a demo host never reaches default_backend, so it never falls back to the dashboard.
    text = once(text, "    use_backend desk_platform if desk_path\n",
                "    use_backend demo_gateway if demo_host\n"
                "    use_backend demo_gateway if !demo_host demo_path\n"
                "    use_backend desk_platform if desk_path\n")

    # 8. The gateway keeps the demo app's own Host, Authorization, cookies, Set-Cookie and
    #    WWW-Authenticate: no header rewrites here, only the health check. WebSockets tunnel.
    return text.rstrip("\n") + (
        "\n\nbackend demo_gateway\n"
        "    timeout server 2m\n"
        "    timeout tunnel 1h\n"
        "    option httpchk GET /healthz\n"
        "    server local 127.0.0.1:8091 check inter 5s\n")


# A browser that opens the site's root at the top level gets the desktop. Not the dashboard in
# the desktop's frame (Sec-Fetch-Dest: iframe), not "/?…" (the desktop's "Full screen" asks for
# "/?plain", and the desktop page sends the installed app there), and only while
# desktop-server is up: its fallback sends /desktop back to "/". No cookie decides it: an
# installed app shares its cookies with the browser's tabs. Any navigation counts, not only
# Sec-Fetch-Dest "document": aoe's service worker re-fetches top-level page loads, and those
# arrive as Sec-Fetch-Dest "empty" (frame loads it leaves alone, so they keep "iframe").
# The target names the dashboard's root in its fragment, "#/": a redirect without a fragment
# keeps the request's own ("/#x"), which the desktop page would read as the path "/x". The "#"
# is quoted, as HAProxy reads one outside quotes as the start of a comment.
HOME_RULE = ("    http-request redirect location \"/desktop#/\" code 302 if METH_GET { path / } !{ query -m found } "
             "{ req.hdr(sec-fetch-mode) -m str navigate } !{ req.hdr(sec-fetch-dest) -m str iframe frame } "
             "{ nbsrv(desk_platform) gt 0 }\n")
# Earlier builds wrote the rule with a desk_plain=1 cookie that also skipped the desktop. The
# desktop page set it in the installed app, and from then on every tab of that browser got the
# plain dashboard at "/". migrate_home puts HOME_RULE in place of that exact line.
LEGACY_HOME_RULE = ("    http-request redirect location \"/desktop#/\" code 302 if METH_GET { path / } !{ query -m found } "
                    "{ req.hdr(sec-fetch-mode) -m str navigate } !{ req.hdr(sec-fetch-dest) -m str iframe frame } "
                    "!{ req.cook(desk_plain) -m str 1 } { nbsrv(desk_platform) gt 0 }\n")


def migrate_home(text):
    """Replace each line that is exactly LEGACY_HOME_RULE, or LEGACY_HOME_RULE with the trailing
    " !demo_host" a --demos build gave it, with HOME_RULE and the same scope. Any other home
    redirect is left as it is, for verify() to refuse."""
    old, new = LEGACY_HOME_RULE.rstrip("\n"), HOME_RULE.rstrip("\n")
    return "\n".join(new + line[len(old):] if line in (old, old + " !demo_host") else line
                     for line in text.split("\n"))

FRAME_RULES = ("http-response set-header x-frame-options", "http-response replace-header content-security-policy")


def frames(line):
    """Header names are case-insensitive, so the framing rules are matched that way."""
    return line.lower().startswith(FRAME_RULES)


REVIEW_ROUTE = "use_backend memory_review if has_cookie { path /memory-review/prepare /memory-review/confirm }"
REVIEW_SOCKET = "server review /ai-memory-review.sock"
REVIEW_TEST = "http-request deny deny_status 403"
REVIEW_HEADERS = ["http-request del-header Authorization", "http-request del-header Cookie"]


def verify(text, demos=False, testing=False):
    """The routing and header rules this script is responsible for, as HAProxy will see them."""
    sec = sections(text)
    fe, aoe, desk = sec.get("frontend aoe_https"), sec.get("backend aoe_dashboard"), sec.get("backend desk_platform")
    check(fe is not None and aoe is not None and desk is not None, "frontend aoe_https or a backend is missing")
    for rule in ("acl desk_path path /desktop", "acl desk_path path_beg /desk-api/", "acl desk_path path_beg /code-view/",
                 "use_backend desk_platform if desk_path", "default_backend aoe_dashboard"):
        check(fe.count(rule) == 1, f"frontend needs exactly one '{rule}'")
    uses = [l for l in fe if l.startswith("use_backend ")]
    if review:
        check(fe.count("acl has_cookie var(txn.has_cookie) -m str 1") == 1,
              "memory review requires the desktop session cookie check")
        check(uses[-1] == REVIEW_ROUTE and uses.count(REVIEW_ROUTE) == 1,
              "memory review needs its own signed-in route after the other tools")
        check(sec.get("backend memory_review") == REVIEW_HEADERS + [REVIEW_TEST if testing else REVIEW_SOCKET],
              "unexpected memory review backend")
    if demos:
        check(uses[:2] == ["use_backend demo_gateway if demo_host", "use_backend demo_gateway if !demo_host demo_path"],
              "the demo gateway must be the frontend's first two use_backends")
        check(uses[2] == "use_backend desk_platform if desk_path",
              "use_backend desk_platform must follow the demo gateway")
    else:
        check(uses[0] == "use_backend desk_platform if desk_path",
              "use_backend desk_platform must be the frontend's first use_backend")
    check(fe.index("use_backend desk_platform if desk_path") < fe.index("default_backend aoe_dashboard"),
          "use_backend desk_platform must come before default_backend")
    unauth = [i for i, l in enumerate(fe) if l.startswith('http-request return status 401') and "Sign in at /login" in l]
    fallback = [i for i, l in enumerate(fe) if words(l).startswith("http-request redirect location / code 302 if { path /desktop }")]
    check(len(unauth) == 1 and len(fallback) == 1 and fallback[0] > unauth[0],
          "the /desktop fallback must come once, after the sign-in check")
    home = [i for i, l in enumerate(fe) if words(l).startswith("http-request redirect location /desktop")]
    home_rule = HOME_RULE if not demos else HOME_RULE.rstrip("\n") + " !demo_host\n"
    check(len(home) == 1 and home[0] > unauth[0] and words(fe[home[0]]) == words(home_rule),
          "the home redirect to /desktop must come once, after the sign-in check, as written")
    check(not any(frames(l) for l in fe), "the frontend still relaxes framing for every response")
    check(all(sum(l.lower().startswith(r) for l in aoe) == 1 for r in FRAME_RULES), "aoe's backend must relax framing once")
    check(not any(frames(l) for l in desk), "the platform's pages must keep their framing headers")
    check("http-request del-header Authorization" in desk, "the platform backend must drop the aoe token")
    servers = [l for l in desk if l.startswith("server ")]
    check(len(servers) == 1 and servers[0].split()[2] == "127.0.0.1:8090", "the platform backend must be 127.0.0.1:8090 only")
    # The /desktop fallback counts healthy servers: without a health check it never fires.
    check("option httpchk GET /desk-api/healthz" in desk and "check" in servers[0].split()[3:],
          "the platform backend must be health-checked")
    check("desktop.html" not in text, "a rule still serves the old static desktop page")
    if demos:
        verify_demos(fe, sec)
    return sec


def verify_demos(fe, sec):
    """The demo gateway rules: who reaches it, what it is handed, and what it never gets."""
    gw = sec.get("backend demo_gateway")
    check(gw is not None, "the demo gateway backend is missing")
    # One DNS label under demo.<domain>, admitted by the host allowlist.
    host_acl = [l for l in fe if l.startswith("acl demo_host ")]
    check(len(host_acl) == 1 and "-m reg -i" in host_acl[0] and host_acl[0].endswith("$"),
          "the frontend needs one demo_host regex ACL for <label>.demo.<domain>")
    deny_host = [l for l in fe if l.startswith("http-request deny unless") and "hdr(host)" in l]
    check(len(deny_host) == 1 and deny_host[0].endswith("|| demo_host"),
          "the host allowlist must also admit demo hosts")
    # The verification header is stripped on the way in and set only for the main-site /demo path.
    check("http-request del-header X-Desktop-Verified" in fe, "an inbound X-Desktop-Verified must be stripped")
    setv = [i for i, l in enumerate(fe) if l.startswith("http-request set-header X-Desktop-Verified 1")]
    check(len(setv) == 1 and "!demo_host" in fe[setv[0]] and "demo_path" in fe[setv[0]]
          and fe.index("http-request del-header X-Desktop-Verified") < setv[0],
          "X-Desktop-Verified must be set only for the main-site /demo path, after the inbound strip")
    # Fetch metadata is rewritten once, by NAV_RULE as written, right after the verification
    # header; nothing else touches Sec-Fetch-* in the frontend or the gateway backend.
    meta = [i for i, l in enumerate(fe) if l.startswith("http-request ") and "sec-fetch-" in l.lower()
            and not l.lower().startswith(("http-request redirect ", "http-request deny "))]
    check(meta == [setv[0] + 1] and words(fe[meta[0]]) == words(NAV_RULE),
          "the Sec-Fetch-Dest rewrite must come once, right after X-Desktop-Verified, as written")
    check(not any("sec-fetch-" in l.lower() for l in gw), "the demo gateway backend must not rewrite fetch metadata")
    # A demo page's credentialed cross-origin request to the main site is denied.
    xorigin = [l for l in fe if l.startswith("http-request deny") and "demo_origin" in l]
    check(len(xorigin) == 1 and "!demo_host" in xorigin[0],
          "a demo page's cross-origin request to the main site must be denied")
    # Every desktop rule in the frontend runs on the main host only (no rule-shape assumptions):
    # the sign-in and basic-auth check, the rate-limit counters, the login/session/logout pages,
    # the next redirect, authorization deletion and token injection, cookie issuing, and so on.
    # Request rules carry the demo_host ACL; response rules carry the request-phase 'txn.on_demo'
    # flag. The guard is never partial: an 'if' rule carries '!demo_host' (or '!{ var… }') and
    # must have no bare '||' of its own, an 'unless' rule carries '|| demo_host' (or '|| { var… }').
    for l in fe:
        if not (l.startswith("http-request ") or l.startswith("http-response ")):
            continue
        if l.startswith(DEMO_SAFE_RULES) or l in (
                "http-request del-header X-Desktop-Verified",
                "http-request set-var(txn.on_demo) int(1) if demo_host"):
            continue
        scoped = "!demo_host" in l or "|| demo_host" in l or "txn.on_demo" in l
        check(scoped, f"a desktop rule is not scoped to the main host: {l}")
        if " if " in l and "unless" not in l:
            check("||" not in l, f"a scoped 'if' rule must not contain an OR (partial guard): {l}")
    # A desktop logout clears this site's cookies (which covers the demo subdomains).
    logout = [l for l in fe if l.startswith("http-request return status 302") and "/logout" in l]
    if logout:
        check(all("Clear-Site-Data" in l and "!demo_host" in l for l in logout),
              "a desktop logout must clear site data and stay on the main host")
    # The main-site /demo path drops the token and the desktop cookies, after the token is set.
    bearer = [i for i, l in enumerate(fe) if l.startswith("http-request set-header Authorization")]
    del_auth = [i for i, l in enumerate(fe) if l.startswith("http-request del-header Authorization") and "demo_path" in l]
    del_cook = [l for l in fe if l.startswith("http-request del-header Cookie") and "demo_path" in l]
    check(bearer and del_auth and del_auth[0] > bearer[0] and del_cook,
          "the /demo path must drop the AoE token and the desktop cookies after the token is injected")
    # The gateway preserves the demo app's own auth and is never given the desktop's.
    gw_servers = [l for l in gw if l.startswith("server ")]
    check(len(gw_servers) == 1 and gw_servers[0].split()[2] == "127.0.0.1:8091",
          "the demo gateway backend must be 127.0.0.1:8091 only")
    check("option httpchk GET /healthz" in gw and "check" in gw_servers[0].split()[3:],
          "the demo gateway backend must be health-checked on /healthz")
    check(not any(l.lower().startswith(("http-request del-header authorization", "http-request del-header cookie")) for l in gw),
          "the demo gateway must preserve the demo app's own Authorization and cookies")
    check(not any(frames(l) for l in gw), "the demo gateway keeps the demo app's framing headers")
    binds = [l for l in fe if l.startswith("bind ")]
    check(binds and all("crt /etc/haproxy/aoe/demos.pem" in b for b in binds),
          "the frontend bind must also serve the demos wildcard certificate")


# The login page may be framed by the desktop page (it then signs in at the top level).
login_rule = re.search(r"(?m)^    http-request return status 200 .*file /etc/haproxy/aoe/login\.html.*$", s)
assert login_rule, "login page rule not found"
rule = login_rule.group(0).replace('X-Frame-Options "DENY"', 'X-Frame-Options "SAMEORIGIN"').replace(
    "frame-ancestors 'none'", "frame-ancestors 'self'")
s = s.replace(login_rule.group(0), rule)

# The desktop page used to be a static file HAProxy returned itself; it outgrew HAProxy's
# reply buffer, so desktop-server serves it now (see the routing below).
s = re.sub(r"(?m)^    # Desktop frame around the dashboard.*\n", "", s)
s = re.sub(r"(?m)^    http-request return status 200 .*file /etc/haproxy/aoe/desktop\.html.*\n", "", s)
# If desktop-server is down, /desktop falls back to the plain dashboard. Signed-in only:
# it goes after the no-session rules. These two lines may carry a trailing !demo_host on a
# config already built with --demos, so they are detected by their stable prefix: idempotent
# whether or not the demo rules are present.
no_session = ('    http-request return status 401 content-type "text/plain" string "Sign in at /login" '
              'hdr Cache-Control "no-store" if !signed_in !has_cookie !public_asset\n')
fallback_rule = "    http-request redirect location / code 302 if { path /desktop } { nbsrv(desk_platform) eq 0 }\n"
if "http-request redirect location / code 302 if { path /desktop } { nbsrv(desk_platform) eq 0 }" not in s:
    assert s.count(no_session) == 1, "expected exactly one sign-in check to anchor the fallback"
    s = s.replace(no_session, no_session + fallback_rule, 1)
s = migrate_home(s)
if 'http-request redirect location "/desktop#/"' not in s:
    assert s.count(fallback_rule) == 1, "expected exactly one /desktop fallback to anchor the home redirect"
    s = s.replace(fallback_rule, fallback_rule + HOME_RULE, 1)

# aoe forbids all framing; allow same-origin framing so the desktop page can embed it. The
# rewrite lives in aoe's backend so it never touches the platform's own pages.
framing = (
    "    # Let the desktop frame (same origin) embed the dashboard; other sites still cannot.\n"
    "    http-response set-header X-Frame-Options SAMEORIGIN if { res.hdr(x-frame-options) -m found }\n"
    "    http-response replace-header Content-Security-Policy \"^(.*)frame-ancestors 'none'(.*)\" "
    "\"\\1frame-ancestors 'self'\\2\"\n")
s = s.replace(framing, "")  # an earlier build put it in the frontend
anchor = "\nbackend aoe_dashboard\n"
s = once(s, anchor, anchor + framing)

# The desktop platform (desktop-server on 127.0.0.1:8090) serves /desktop, the code view
# (/code-view/) and /desk-api/ to signed-in users. use_backend is evaluated after every
# http-request rule, so the login checks above apply first. The backend drops the aoe token
# HAProxy injects for the dashboard. The code view's line comes on its own, after the others:
# a config built before the code view existed has those already.
anchor = "    acl wants_html req.hdr(accept) -m sub text/html\n"
s = once(s, anchor, anchor + "    acl desk_path path /desktop\n    acl desk_path path_beg /desk-api/\n")
anchor = "    acl desk_path path_beg /desk-api/\n"
s = once(s, anchor, anchor + "    acl desk_path path_beg /code-view/\n")
anchor = "    default_backend aoe_dashboard\n"
if "    use_backend desk_platform if desk_path\n" not in s:
    s = once(s, anchor, "    use_backend desk_platform if desk_path\n" + anchor)
if "\nbackend desk_platform\n" not in s:
    s = s.rstrip("\n") + (
        "\n\nbackend desk_platform\n"
        "    timeout server 2m\n"
        "    option httpchk GET /desk-api/healthz\n"
        "    http-request del-header Authorization\n"
        "    server local 127.0.0.1:8090 check inter 5s\n")
LOG_LINES = ('    log-format "fe=%ft be=%b/%s acp=%[var(txn.log_acp)] status=%ST '
             'ms=%TR/%Tw/%Tc/%Tr/%Ta bytes=%B term=%ts"\n'
             '    error-log-format "fe=%ft connection_error=%[fc_err]"\n')
ACP_MARK = "    http-request set-var(txn.log_acp) int(1) if { path_reg ^/sessions/[0-9a-f]{16}/acp/ws$ }"


def add_logging(text, demos):
    """Log the frontend's requests, marking aoe's ACP WebSocket. Idempotent: lines already in
    place stay where they are. "no log" is replaced, otherwise the lines go after the bind line.
    The marker is scoped to the main host with --demos (scope_to_main_host adds the same
    "!demo_host" to a marker built without --demos)."""
    start, end = frontend_region(text)
    fe = text[start:end]
    if LOG_LINES not in fe:
        check(fe.count("    log-format ") == 0 and fe.count("    error-log-format ") == 0,
              "the frontend has other log formats")
        if fe.count("\n    no log\n") == 1:
            fe = fe.replace("\n    no log\n", "\n" + LOG_LINES, 1)
        else:
            check("\n    no log\n" not in fe, "the frontend has more than one 'no log'")
            bind = re.search(r"(?m)^    bind .*\n", fe)
            check(bind, "frontend bind line not found")
            fe = fe[:bind.end()] + LOG_LINES + fe[bind.end():]
    mark = ACP_MARK + (" !demo_host" if demos else "") + "\n"
    # Always strip the managed marker and put it back once at its anchor: scope_to_main_host
    # leaves an earlier build's marker before the demo_host ACL, which HAProxy rejects.
    fe = "".join(l for l in fe.splitlines(True)
                 if not l.strip().startswith("http-request set-var(txn.log_acp) "))
    anchor = "    acl demo_path path_beg /demo/\n" if demos else LOG_LINES
    check(fe.count(anchor) == 1, "logging anchor not found exactly once")
    fe = fe.replace(anchor, anchor + mark, 1)
    check(fe.count("set-var(txn.log_acp)") == 1, "expected exactly one ACP log marker")
    logging = [l.strip() for l in fe.splitlines()
               if re.match(r"\s*(log-format|error-log-format|no\s+log)(\s|$)", l)]
    check(logging == [l.strip() for l in LOG_LINES.splitlines()],
          f"the frontend's logging is not exactly the expected two lines: {logging}")
    return text[:start] + fe + text[end:]


if demos:
    s = add_demos(s)
# Preserve an existing review route when upgrading an installed desktop.
if review or "backend memory_review" in s:
    review = True
    if "backend memory_review" not in s:
        anchor = "    default_backend aoe_dashboard\n"
        s = once(s, anchor, "    " + REVIEW_ROUTE + "\n" + anchor)
        s = s.rstrip("\n") + "\n\nbackend memory_review\n" + "".join(
            "    " + line + "\n" for line in REVIEW_HEADERS + [REVIEW_SOCKET])
s = add_logging(s, demos)
live = verify(s, demos)

# Test instance: the live global section's privilege drop, then everything from defaults on.
drop = [l for l in live.get("global", []) if l.split()[0] in ("user", "group", "uid", "gid")]
t = "global\n    log stdout format raw local0\n" + "".join(f"    {l}\n" for l in drop) + s[s.index("\ndefaults"):]
t = re.sub(r"(?m)^\s*errorfile .*\n", "", t)
t, n = re.subn(r"(?m)^(\s*user \S+ password )\S+", lambda m: m.group(1) + test_hash, t)
check(n == 1, "expected exactly one userlist user")
t, n = re.subn(r"(?m)^(\s*bind\s+)\S+(\s.*)?$", lambda m: m.group(1) + "127.0.0.1:18443" + (m.group(2) or ""), t)
check(n == 1, "expected exactly one bind line")
allow = re.search(r"(?m)^    http-request deny unless \{ hdr\(host\) -i ([^}]*)\}", t)
check(allow, "host allowlist not found")
domain = next((h for h in allow.group(1).split() if ":" not in h and not re.fullmatch(r"[0-9.]+", h)), None)
check(domain, "no domain name in the host allowlist")
t = t.replace(allow.group(0), allow.group(0)[:-1] + f"{domain}:18443 }}")
# The login page from this tree, with the owner's name left out (desktop-server
# --print-login-page fills it in for the live page).
test_login = (here.parent / "web" / "login.html").read_text().replace("<!--owner-->", "")
t = t.replace("/etc/haproxy/aoe/login.html", str(out.resolve() / "test-login.html"))
# Its own session: cookies are not port-scoped, so the test instance must neither accept the
# live cookie nor hand out the live secret.
secret = secrets.token_hex(24)
test_maps = {out.resolve() / "test-session.map": f"{secret} 1\n",
             out.resolve() / "test-cookie.map": f"aoe_test_sess {secret}\n"}
t = t.replace("aoe_sess", "aoe_test_sess")
t = t.replace("/etc/haproxy/aoe/session.map", str(out.resolve() / "test-session.map"))
t = t.replace("/etc/haproxy/aoe/cookie.map", str(out.resolve() / "test-cookie.map"))
# The test instance rewrites Host to the live domain so aoe accepts the test port; scope it
# to the main host (when demos are on) so a demo host keeps its real Host and still routes to
# the gateway. The rewrite goes before the frontend's first use_backend, whichever it is.
host_guard = " if !demo_host" if demos else ""
origin_guard = " !demo_host" if demos else ""
first_use = re.search(r"(?m)^    use_backend \S.*$", t)
check(first_use, "the test instance has no use_backend")
t = t.replace(first_use.group(0) + "\n",
              f"    http-request set-header Host {domain}{host_guard}\n"
              f"    http-request set-header Origin https://{domain} if {{ req.hdr(origin) -m str https://{domain}:18443 }}{origin_guard}\n"
              + first_use.group(0) + "\n", 1)
if review:
    t = t.replace(REVIEW_SOCKET, REVIEW_TEST)
test = verify(t, demos, testing=True)
binds = [l for sec in test.values() for l in sec if l.startswith("bind ")]
check(binds and all(l.startswith("bind 127.0.0.1:18443 ") for l in binds), "the test instance must listen on 127.0.0.1:18443 only")
check(any(h.startswith("userlist ") for h in test), "the test instance lost its userlist")
check("aoe_sess" not in t.replace("aoe_test_sess", "") and "/etc/haproxy/aoe/session.map" not in t,
      "the test instance still uses the live session")
# Only its own session maps, and the aoe token map the dashboard needs.
maps = set(re.findall(r"[^\s,()]+\.map\b", t))
allowed = {str(p) for p in test_maps} | {"/etc/haproxy/aoe/bootstrap.map"}
check(maps <= allowed, f"the test instance references other maps: {sorted(maps - allowed)}")

# Everything checked: write.
for path, text in test_maps.items():
    write_private(path, text)
write_private(out / "test-login.html", test_login)
write_private(out / "haproxy.cfg.candidate", s)
write_private(out / "haproxy.cfg.test", t)
print("wrote", out / "haproxy.cfg.candidate", "and", out / "haproxy.cfg.test")
