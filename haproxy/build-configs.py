#!/usr/bin/env python3
"""Build the HAProxy configs for the login page, the desktop frame, the code view and the platform.

Usage: sudo cat /etc/haproxy/haproxy.cfg | python3 -I build-configs.py <out-dir> <test-password-hash>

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
out = pathlib.Path(sys.argv[1])
if out.is_symlink():
    sys.exit(f"build-configs: {out} is a symlink; give a real directory")
out.mkdir(mode=0o700, parents=True, exist_ok=True)
out.chmod(0o700)  # an existing directory keeps its own mode otherwise
test_hash = sys.argv[2]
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


# A browser that opens the site's root at the top level gets the desktop. Not the dashboard in
# the desktop's frame (Sec-Fetch-Dest: iframe), not "/?…" (the desktop's "Full screen" asks for
# "/?plain"), not the installed app (the desktop page sets desk_plain=1 there), and only while
# desktop-server is up: its fallback sends /desktop back to "/". Any navigation counts, not only
# Sec-Fetch-Dest "document": aoe's service worker re-fetches top-level page loads, and those
# arrive as Sec-Fetch-Dest "empty" (frame loads it leaves alone, so they keep "iframe").
# The target names the dashboard's root in its fragment, "#/": a redirect without a fragment
# keeps the request's own ("/#x"), which the desktop page would read as the path "/x". The "#"
# is quoted, as HAProxy reads one outside quotes as the start of a comment.
HOME_RULE = ("    http-request redirect location \"/desktop#/\" code 302 if METH_GET { path / } !{ query -m found } "
             "{ req.hdr(sec-fetch-mode) -m str navigate } !{ req.hdr(sec-fetch-dest) -m str iframe frame } "
             "!{ req.cook(desk_plain) -m str 1 } { nbsrv(desk_platform) gt 0 }\n")

FRAME_RULES = ("http-response set-header x-frame-options", "http-response replace-header content-security-policy")


def frames(line):
    """Header names are case-insensitive, so the framing rules are matched that way."""
    return line.lower().startswith(FRAME_RULES)


def verify(text):
    """The routing and header rules this script is responsible for, as HAProxy will see them."""
    sec = sections(text)
    fe, aoe, desk = sec.get("frontend aoe_https"), sec.get("backend aoe_dashboard"), sec.get("backend desk_platform")
    check(fe is not None and aoe is not None and desk is not None, "frontend aoe_https or a backend is missing")
    for rule in ("acl desk_path path /desktop", "acl desk_path path_beg /desk-api/", "acl desk_path path_beg /code-view/",
                 "use_backend desk_platform if desk_path", "default_backend aoe_dashboard"):
        check(fe.count(rule) == 1, f"frontend needs exactly one '{rule}'")
    uses = [l for l in fe if l.startswith("use_backend ")]
    check(uses[0] == "use_backend desk_platform if desk_path",
          "use_backend desk_platform must be the frontend's first use_backend")
    check(fe.index("use_backend desk_platform if desk_path") < fe.index("default_backend aoe_dashboard"),
          "use_backend desk_platform must come before default_backend")
    unauth = [i for i, l in enumerate(fe) if l.startswith('http-request return status 401') and "Sign in at /login" in l]
    fallback = [i for i, l in enumerate(fe) if words(l).startswith("http-request redirect location / code 302 if { path /desktop }")]
    check(len(unauth) == 1 and len(fallback) == 1 and fallback[0] > unauth[0],
          "the /desktop fallback must come once, after the sign-in check")
    home = [i for i, l in enumerate(fe) if words(l).startswith("http-request redirect location /desktop")]
    check(len(home) == 1 and home[0] > unauth[0] and words(fe[home[0]]) == words(HOME_RULE),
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
    return sec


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
# it goes after the no-session rules.
no_session = ('    http-request return status 401 content-type "text/plain" string "Sign in at /login" '
              'hdr Cache-Control "no-store" if !signed_in !has_cookie !public_asset\n')
fallback_rule = "    http-request redirect location / code 302 if { path /desktop } { nbsrv(desk_platform) eq 0 }\n"
s = once(s, no_session, no_session + fallback_rule)
s = once(s, fallback_rule, fallback_rule + HOME_RULE)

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
s = once(s, anchor, "    use_backend desk_platform if desk_path\n" + anchor)
if "\nbackend desk_platform\n" not in s:
    s = s.rstrip("\n") + (
        "\n\nbackend desk_platform\n"
        "    timeout server 2m\n"
        "    option httpchk GET /desk-api/healthz\n"
        "    http-request del-header Authorization\n"
        "    server local 127.0.0.1:8090 check inter 5s\n")
live = verify(s)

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
t = t.replace("    use_backend desk_platform if desk_path\n",
              f"    http-request set-header Host {domain}\n"
              f"    http-request set-header Origin https://{domain} if {{ req.hdr(origin) -m str https://{domain}:18443 }}\n"
              "    use_backend desk_platform if desk_path\n", 1)
test = verify(t)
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
