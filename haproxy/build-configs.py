#!/usr/bin/env python3
"""Build the HAProxy configs for the login page, the desktop frame and the platform.

Usage: sudo cat /etc/haproxy/haproxy.cfg | python3 -I build-configs.py <out-dir> <test-password-hash>

Reads the live config on stdin and writes two files to <out-dir>:
  haproxy.cfg.candidate  the live config with the desktop and platform rules added
                         (idempotent: running it on its own output changes nothing)
  haproxy.cfg.test       the same frontend on 127.0.0.1:18443 with a throwaway password,
                         the login page from ../web, and Host/Origin rewritten to the
                         live domain (the first name in the host allowlist) so aoe
                         accepts the test port; it uses the desktop-server on
                         127.0.0.1:8090 like the live config
"""
import pathlib
import re
import sys

out = pathlib.Path(sys.argv[1])
test_hash = sys.argv[2]
here = pathlib.Path(__file__).resolve().parent
s = sys.stdin.read()


def once(text, old, new):
    if new in text:
        return text
    assert text.count(old) == 1, f"expected exactly one match for: {old[:70]!r}"
    return text.replace(old, new)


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
s = once(s, no_session, no_session + (
    "    http-request redirect location / code 302 if { path /desktop } { nbsrv(desk_platform) eq 0 }\n"))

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

# The desktop platform (desktop-server on 127.0.0.1:8090) serves /desktop and /desk-api/ to
# signed-in users. use_backend is evaluated after every http-request rule, so the login
# checks above apply first. The backend drops the aoe token HAProxy injects for the dashboard.
anchor = "    acl wants_html req.hdr(accept) -m sub text/html\n"
s = once(s, anchor, anchor + "    acl desk_path path /desktop\n    acl desk_path path_beg /desk-api/\n")
anchor = "    default_backend aoe_dashboard\n"
s = once(s, anchor, "    use_backend desk_platform if desk_path\n" + anchor)
if "\nbackend desk_platform\n" not in s:
    s = s.rstrip("\n") + (
        "\n\nbackend desk_platform\n"
        "    timeout server 2m\n"
        "    option httpchk GET /desk-api/healthz\n"
        "    http-request del-header Authorization\n"
        "    server local 127.0.0.1:8090 check inter 5s\n")
(out / "haproxy.cfg.candidate").write_text(s)

# Test instance.
t = "global\n    log stdout format raw local0\n" + s[s.index("\ndefaults"):]
t = re.sub(r"(?m)^\s*errorfile .*\n", "", t)
t = re.sub(r"(?m)^(\s*user \S+ password )\S+", lambda m: m.group(1) + test_hash, t)
t = t.replace("bind :443 ssl", "bind 127.0.0.1:18443 ssl")
allow = re.search(r"(?m)^    http-request deny unless \{ hdr\(host\) -i ([^}]*)\}", t)
assert allow, "host allowlist not found"
hosts = allow.group(1).split()
domain = next(h for h in hosts if ":" not in h and not re.fullmatch(r"[0-9.]+", h))
t = t.replace(allow.group(0), allow.group(0)[:-1] + f"{domain}:18443 }}")
t = t.replace("/etc/haproxy/aoe/login.html", str(here.parent / "web" / "login.html"))
t = t.replace("    use_backend desk_platform if desk_path\n",
              f"    http-request set-header Host {domain}\n"
              f"    http-request set-header Origin https://{domain} if {{ req.hdr(origin) -m found }}\n"
              "    use_backend desk_platform if desk_path\n", 1)
(out / "haproxy.cfg.test").write_text(t)
print("wrote", out / "haproxy.cfg.candidate", "and", out / "haproxy.cfg.test")
