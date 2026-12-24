#!/usr/bin/env python3
"""Checks build-configs.py on a made-up config shaped like the live one (no secrets in it).

Run: python3 -m unittest discover -s haproxy -p 'test_*.py'
"""
import os
import pathlib
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
BUILDER = HERE / "build-configs.py"

HAPROXY = shutil.which("haproxy") or next(
    (p for p in ("/usr/sbin/haproxy", "/usr/local/sbin/haproxy") if os.path.exists(p)), None)

LIVE = """global
    log /dev/log local0
    user haproxy
    group haproxy
    daemon

defaults
    mode http
    timeout connect 5s
    timeout client 1m
    timeout server 1m
    errorfile 503 /etc/haproxy/errors/503.http

userlist aoe_web_users
    user owner password $6$livesalt$livehash

frontend aoe_https
    bind :443 ssl crt /etc/haproxy/certs/site.pem
    http-request deny unless { hdr(host) -i desk.example.test 203.0.113.7 }
    acl signed_in req.cook(aoe_sess),map(/etc/haproxy/aoe/session.map) -m found
    acl has_cookie req.cook(aoe_sess) -m found
    acl public_asset path /favicon.ico /manifest.json
    acl wants_html req.hdr(accept) -m sub text/html
    http-request return status 200 content-type "text/html" file /etc/haproxy/aoe/login.html hdr X-Frame-Options "DENY" hdr Content-Security-Policy "default-src 'self'; frame-ancestors 'none'" if { path /login }
    http-request return status 204 hdr Set-Cookie "%[str(x),map(/etc/haproxy/aoe/cookie.map)]; Path=/; Secure; HttpOnly" if { path /login/session } METH_POST { http_auth(aoe_web_users) }
    http-request redirect location /login if !signed_in wants_html
    http-request return status 401 content-type "text/plain" string "Sign in at /login" hdr Cache-Control "no-store" if !signed_in !has_cookie !public_asset
    http-request set-header Authorization "Bearer %[str(x),map(/etc/haproxy/aoe/bootstrap.map)]"
    default_backend aoe_dashboard

backend aoe_dashboard
    server aoe 127.0.0.1:8080
"""

# The live frontend after the desktop rules are installed (sanitised, no secrets): the shape
# --demos actually runs on. It is richer than LIVE — a rate limiter, HTTP basic auth through
# a stick-table counter, a full login/session/logout/next flow, Authorization deletion and
# bearer injection, response cookie issuing and token scrubbing — so it exercises the generic
# host scoping rather than a handful of fixed rule shapes.
REAL = """global
    log /dev/log local0
    user haproxy
    group haproxy
    daemon

defaults
    mode http
    timeout connect 5s
    timeout client 1m
    timeout server 1m
    errorfile 503 /etc/haproxy/errors/503.http

userlist aoe_web_users
    user owner password $6$livesalt$livehash

frontend aoe_https
    bind :443 ssl crt /etc/haproxy/certs/site.pem alpn h2,http/1.1
    http-request deny unless { hdr(host) -i 203.0.113.7 203.0.113.7:443 desk.example.test desk.example.test:443 }
    stick-table type ip size 20k expire 10m store gpc0_rate(1m)
    http-request track-sc0 src
    http-request deny deny_status 429 if { sc_gpc0_rate(0) ge 12 }
    http-request set-var(txn.aoe_login) http_auth(aoe_web_users)
    acl signed_in var(txn.aoe_login) -m bool
    http-request sc-inc-gpc0(0) if { req.hdr(Authorization) -m found } !signed_in
    acl public_asset path /manifest.json /icon-192.png /icon-512.png /favicon.ico /apple-touch-icon.png /apple-touch-icon-precomposed.png
    http-request set-var(txn.has_cookie) req.cook(aoe_sess),map_str(/etc/haproxy/aoe/session.map,0)
    acl has_cookie var(txn.has_cookie) -m str 1
    acl login_page path /login
    acl login_api path /login/session
    acl wants_html req.hdr(accept) -m sub text/html
    acl desk_path path /desktop
    acl desk_path path_beg /desk-api/
    acl desk_path path_beg /code-view/
    http-request return status 200 content-type "text/html; charset=utf-8" file /etc/haproxy/aoe/login.html hdr Cache-Control "no-store" hdr X-Frame-Options "SAMEORIGIN" hdr X-Robots-Tag "noindex" hdr Content-Security-Policy "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'self'; base-uri 'none'" if login_page METH_GET
    http-request return status 204 hdr Set-Cookie "aoe_sess=%[str(aoe_sess),map(/etc/haproxy/aoe/cookie.map)]; Path=/; Secure; HttpOnly; SameSite=Lax; Max-Age=2592000" hdr Cache-Control "no-store" if login_api METH_POST signed_in
    http-request return status 401 content-type "text/plain" string "Wrong username or password" hdr Cache-Control "no-store" if login_api
    http-request return status 302 hdr Location "/login" hdr Set-Cookie "aoe_sess=testcookie; Path=/; Secure; HttpOnly; SameSite=Lax; Max-Age=0" hdr Cache-Control "no-store" if { path /logout }
    http-request redirect location "/login?next=%[url,url_enc]" code 302 if METH_GET wants_html !signed_in !has_cookie !public_asset
    http-request return status 401 content-type "text/plain" string "Sign in at /login" hdr Cache-Control "no-store" if !signed_in !has_cookie !public_asset
    http-request redirect location / code 302 if { path /desktop } { nbsrv(desk_platform) eq 0 }
    http-request redirect location "/desktop#/" code 302 if METH_GET { path / } !{ query -m found } { req.hdr(sec-fetch-mode) -m str navigate } !{ req.hdr(sec-fetch-dest) -m str iframe frame } { nbsrv(desk_platform) gt 0 }
    http-response set-header Set-Cookie "aoe_sess=%[str(aoe_sess),map(/etc/haproxy/aoe/cookie.map)]; Path=/; Secure; HttpOnly; SameSite=Lax; Max-Age=2592000" if signed_in !has_cookie
    http-request del-header Authorization
    http-request redirect location / code 302 if METH_GET { path -m str / } { urlp(token) -m found }
    http-request set-header Authorization "Bearer %[str(x),map(/etc/haproxy/aoe/bootstrap.map)]"
    http-request set-header X-Forwarded-For %[src]
    http-request set-header X-Forwarded-Proto https
    http-response del-header X-Aoe-Token
    use_backend desk_platform if desk_path
    default_backend aoe_dashboard

backend aoe_dashboard
    # Let the desktop frame (same origin) embed the dashboard; other sites still cannot.
    http-response set-header X-Frame-Options SAMEORIGIN if { res.hdr(x-frame-options) -m found }
    http-response replace-header Content-Security-Policy "^(.*)frame-ancestors 'none'(.*)" "\\1frame-ancestors 'self'\\2"
    server aoe 127.0.0.1:8080

backend desk_platform
    timeout server 2m
    option httpchk GET /desk-api/healthz
    http-request del-header Authorization
    server local 127.0.0.1:8090 check inter 5s
"""


def build(config, demos=False, out=None, review=False):
    """Run the builder on config; return (candidate, test config). With out= the files are
    kept in that directory (its maps, login and certs are referenced by the test config)."""
    def run(outdir):
        args = [sys.executable, "-I", str(BUILDER), str(outdir), "$6$testsalt$testhash"]
        if demos:
            args.append("--demos")
        if review:
            args.append("--memory-review")
        subprocess.run(args, input=config, text=True, check=True, capture_output=True)
        return (outdir / "haproxy.cfg.candidate").read_text(), (outdir / "haproxy.cfg.test").read_text()
    if out is not None:
        return run(out)
    with tempfile.TemporaryDirectory() as tmp:
        return run(pathlib.Path(tmp) / "build")


def frontend(cfg):
    """The frontend block, as its stripped lines."""
    fe = cfg[cfg.index("frontend aoe_https"):cfg.index("\nbackend aoe_dashboard")]
    return [l.strip() for l in fe.splitlines() if l.strip()]


class BuildConfigs(unittest.TestCase):
    def test_review_is_signed_in_isolated_and_disabled_for_test_passwords(self):
        live, test = build(REAL, demos=True, review=True)
        self.assertIn("use_backend memory_review if has_cookie { path /memory-review/prepare /memory-review/confirm }", live)
        self.assertIn("backend memory_review\n    http-request del-header Authorization\n    http-request del-header Cookie\n    server review /ai-memory-review.sock", live)
        self.assertNotIn("ai-memory-review.sock", test)
        self.assertIn("http-request deny deny_status 403", test)
        self.assertEqual(build(live, demos=True)[0], live)
        with self.assertRaises(subprocess.CalledProcessError):
            build(live.replace("if has_cookie { path /memory-review", "if { path /memory-review"), demos=True)


    def test_routes_the_code_view_to_the_platform(self):
        cand, test = build(LIVE)
        for cfg in (cand, test):
            fe = cfg[cfg.index("frontend aoe_https"):cfg.index("backend aoe_dashboard")]
            for rule in ("acl desk_path path /desktop", "acl desk_path path_beg /desk-api/",
                         "acl desk_path path_beg /code-view/"):
                self.assertEqual(fe.count(rule + "\n"), 1, rule)
            self.assertLess(fe.index("http-request return status 401"), fe.index("use_backend desk_platform if desk_path"))
        self.assertIn("http-request del-header Authorization", cand[cand.index("backend desk_platform"):])
        self.assertNotIn("livehash", test)

    def test_idempotent_and_upgrades_an_earlier_build(self):
        cand, _ = build(LIVE)
        again, _ = build(cand)
        self.assertEqual(again, cand)
        # A config built before the code view existed gets the one new rule.
        earlier = cand.replace("    acl desk_path path_beg /code-view/\n", "")
        self.assertNotEqual(earlier, cand)
        upgraded, _ = build(earlier)
        self.assertEqual(upgraded, cand)


class Logging(unittest.TestCase):
    LOG = ('log-format "fe=%ft be=%b/%s acp=%[var(txn.log_acp)] status=%ST '
           'ms=%TR/%Tw/%Tc/%Tr/%Ta bytes=%B term=%ts"')
    ERR = 'error-log-format "fe=%ft connection_error=%[fc_err]"'
    MARK = "http-request set-var(txn.log_acp) int(1) if { path_reg ^/sessions/[0-9a-f]{16}/acp/ws$ }"

    def test_replaces_no_log_and_is_idempotent(self):
        with_no_log = LIVE.replace("    bind :443 ssl crt /etc/haproxy/certs/site.pem\n",
                                   "    bind :443 ssl crt /etc/haproxy/certs/site.pem\n    no log\n")
        for demos in (False, True):
            cand, test = build(with_no_log, demos)
            mark = self.MARK + (" !demo_host" if demos else "")
            for cfg in (cand, test):
                fe = frontend(cfg)
                self.assertNotIn("no log", fe)
                self.assertEqual((fe.count(self.LOG), fe.count(self.ERR), fe.count(mark)), (1, 1, 1))
                after = "acl demo_path path_beg /demo/" if demos else self.ERR
                self.assertEqual(fe[fe.index(after) + 1], mark)
            self.assertEqual(build(cand, demos)[0], cand)
            self.assertIn("log /dev/log local0", cand)

    def test_inserts_after_bind_and_upgrades_to_demos(self):
        plain, _ = build(LIVE)
        fe = frontend(plain)
        self.assertEqual(fe[2:5], [self.LOG, self.ERR, self.MARK])
        upgraded, _ = build(plain, demos=True)
        fe = frontend(upgraded)
        self.assertEqual(sum("txn.log_acp) int(1)" in l for l in fe), 1)
        mark = self.MARK + " !demo_host"
        self.assertEqual(fe[fe.index("acl demo_path path_beg /demo/") + 1], mark)
        self.assertLess(next(i for i, l in enumerate(fe) if l.startswith("acl demo_host ")), fe.index(mark))
        self.assertEqual(build(upgraded, demos=True)[0], upgraded)

    def test_refuses_a_conflicting_log_format(self):
        plain, _ = build(LIVE)
        extra = plain.replace("    " + self.ERR + "\n",
                              "    " + self.ERR + "\n      log-format \"%ci\"\n", 1)
        with self.assertRaises(subprocess.CalledProcessError) as err:
            build(extra)
        self.assertIn("logging", err.exception.stderr)


class Demos(unittest.TestCase):
    """--demos adds the demo gateway routing without touching the default build."""

    def test_opt_in_leaves_the_default_build_unchanged(self):
        plain, plain_test = build(LIVE)
        self.assertNotIn("demo_gateway", plain)
        self.assertNotIn("demo_host", plain)
        self.assertNotIn("demo_gateway", plain_test)
        cand, _ = build(LIVE, demos=True)
        self.assertIn("backend demo_gateway", cand)
        # Everything the default build produced is still there, verbatim, before the demo additions.
        self.assertIn("backend desk_platform", cand)
        self.assertIn("    server local 127.0.0.1:8090 check inter 5s\n", cand)

    def test_routes_demo_host_and_demo_path_to_the_gateway(self):
        cand, _ = build(LIVE, demos=True)
        fe = frontend(cand)
        uses = [l for l in fe if l.startswith("use_backend ")]
        self.assertEqual(uses[:2], ["use_backend demo_gateway if demo_host",
                                     "use_backend demo_gateway if !demo_host demo_path"])
        self.assertEqual(uses[2], "use_backend desk_platform if desk_path")
        # The demo gateway never reaches the dashboard default, and a demo host never falls back.
        self.assertLess(fe.index("use_backend demo_gateway if demo_host"),
                        fe.index("default_backend aoe_dashboard"))
        gw = cand[cand.index("\nbackend demo_gateway\n"):]
        self.assertIn("server local 127.0.0.1:8091 check inter 5s", gw)
        self.assertIn("option httpchk GET /healthz", gw)

    def test_site_auth_runs_before_the_gateway_for_the_demo_path(self):
        cand, _ = build(LIVE, demos=True)
        fe = frontend(cand)
        # The sign-in rules are http-request (evaluated before any use_backend) and scoped to
        # the main host, so /demo and /demo/NAME demand a session first, then route to the gateway.
        auth = next(l for l in fe if l.startswith("http-request return status 401"))
        self.assertIn("!demo_host", auth)
        self.assertIn("use_backend demo_gateway if !demo_host demo_path", fe)
        self.assertIn("acl demo_path path /demo", fe)
        self.assertIn("acl demo_path path_beg /demo/", fe)

    def test_demo_path_scrubs_the_desktop_credentials(self):
        cand, _ = build(LIVE, demos=True)
        fe = frontend(cand)
        # Any inbound verification header is dropped first; the proxy sets it only here.
        self.assertIn("http-request del-header X-Desktop-Verified", fe)
        setv = next(i for i, l in enumerate(fe) if l.startswith("http-request set-header X-Desktop-Verified 1"))
        self.assertIn("!demo_host", fe[setv])
        self.assertIn("demo_path", fe[setv])
        self.assertLess(fe.index("http-request del-header X-Desktop-Verified"), setv)
        # The AoE token is injected on the main host, then removed before the gateway sees it,
        # along with every desktop cookie.
        bearer = next(i for i, l in enumerate(fe) if l.startswith("http-request set-header Authorization"))
        del_auth = next(i for i, l in enumerate(fe)
                        if l.startswith("http-request del-header Authorization") and "demo_path" in l)
        self.assertGreater(del_auth, bearer)
        self.assertIn("http-request del-header Cookie if !demo_host demo_path", fe)

    def test_gateway_keeps_the_demo_apps_own_auth(self):
        cand, _ = build(LIVE, demos=True)
        gw = cand[cand.index("\nbackend demo_gateway\n"):]
        # No header surgery in the gateway backend: the demo app's Host, Authorization, cookies,
        # Set-Cookie and WWW-Authenticate pass through, and it keeps its own framing headers.
        self.assertNotIn("del-header Authorization", gw)
        self.assertNotIn("del-header Cookie", gw)
        self.assertNotIn("x-frame-options", gw.lower())
        self.assertNotIn("content-security-policy", gw.lower())

    def test_blocks_credentialed_cross_origin_from_a_demo(self):
        cand, _ = build(LIVE, demos=True)
        fe = frontend(cand)
        deny = [l for l in fe if l.startswith("http-request deny") and "demo_origin" in l]
        self.assertEqual(len(deny), 1)
        self.assertIn("!demo_host", deny[0])
        # The origin ACL names the demo subdomains; a demo page's fetch or WebSocket to the
        # main site carries that Origin and is refused.
        origin_acl = next(l for l in fe if l.startswith("acl demo_origin "))
        pat = origin_acl.split("-m reg -i ", 1)[1]
        rx = re.compile(pat, re.IGNORECASE)
        self.assertTrue(rx.match("https://foo.demo.desk.example.test"))
        self.assertTrue(rx.match("https://foo.demo.desk.example.test:443"))
        self.assertFalse(rx.match("https://desk.example.test"))
        self.assertFalse(rx.match("https://foo.demo.desk.example.test.evil.test"))

    def test_demo_host_is_exactly_one_label_under_the_demo_domain(self):
        cand, _ = build(LIVE, demos=True)
        fe = frontend(cand)
        host_acl = next(l for l in fe if l.startswith("acl demo_host "))
        pat = host_acl.split("-m reg -i ", 1)[1]
        rx = re.compile(pat, re.IGNORECASE)
        self.assertTrue(rx.match("app.demo.desk.example.test"))
        self.assertTrue(rx.match("my-app.demo.desk.example.test"))
        self.assertTrue(rx.match("app.demo.desk.example.test:18443"))
        self.assertFalse(rx.match("a.b.demo.desk.example.test"))   # two labels
        self.assertFalse(rx.match("demo.desk.example.test"))       # no label
        self.assertFalse(rx.match("-app.demo.desk.example.test"))  # leading hyphen
        self.assertFalse(rx.match("app.demo.desk.example.test.evil.test"))
        self.assertFalse(rx.match("app_x.demo.desk.example.test")) # underscore

    def test_demo_host_never_served_the_desktop_login_or_token(self):
        cand, _ = build(LIVE, demos=True)
        fe = frontend(cand)
        # Every rule that would serve the login page, a 401, a desktop redirect, or inject the
        # AoE token is scoped to the main host, so a demo host gets none of them.
        for prefix in ("http-request return status 200", "http-request return status 204",
                       "http-request redirect location /login", "http-request return status 401",
                       "http-request redirect location /", 'http-request redirect location "/desktop#/"',
                       "http-request set-header Authorization"):
            for l in (l for l in fe if l.startswith(prefix)):
                self.assertIn("!demo_host", l, l)

    def test_bind_serves_the_wildcard_certificate(self):
        cand, test = build(LIVE, demos=True)
        for cfg in (cand, test):
            bind = next(l for l in frontend(cfg) if l.startswith("bind "))
            self.assertIn("crt /etc/haproxy/aoe/demos.pem", bind)

    def test_test_instance_keeps_demo_routing_and_its_throwaway_session(self):
        _, test = build(LIVE, demos=True)
        fe = frontend(test)
        # The Host rewrite that lets aoe accept the test port is scoped to the main host, so a
        # demo host keeps its real Host and still resolves to the gateway on the test instance.
        host = next(l for l in fe if l.startswith("http-request set-header Host "))
        self.assertTrue(host.endswith("!demo_host"), host)
        self.assertIn("use_backend demo_gateway if demo_host", fe)
        self.assertNotIn("livehash", test)
        self.assertNotIn("aoe_sess ", test.replace("aoe_test_sess", ""))

    def test_demos_build_is_idempotent(self):
        cand, _ = build(LIVE, demos=True)
        again, _ = build(cand, demos=True)
        self.assertEqual(again, cand)


class DemosRealFrontend(unittest.TestCase):
    """--demos on the real installed frontend (REAL): the rich rule set, scoped generically."""

    def test_default_build_only_adds_logging_to_the_installed_frontend(self):
        # The desktop rules are already present, so the default build adds only the three
        # logging lines after bind, and REAL is otherwise unchanged.
        cand, _ = build(REAL)
        added = "".join(f"    {l}\n" for l in (Logging.LOG, Logging.ERR, Logging.MARK))
        bind = "    bind :443 ssl crt /etc/haproxy/certs/site.pem alpn h2,http/1.1\n"
        self.assertEqual(cand.count(bind + added), 1)
        self.assertEqual(cand.replace(bind + added, bind, 1), REAL)
        self.assertNotIn("demo_gateway", cand)

    def test_every_desktop_rule_is_scoped_to_the_main_host(self):
        cand, _ = build(REAL, demos=True)
        fe = frontend(cand)
        safe = ("http-request deny unless { hdr(host)", "http-request track-sc0",
                "http-request set-header X-Forwarded-For", "http-request set-header X-Forwarded-Proto",
                "http-response del-header X-Aoe-Token")
        infra = ("http-request del-header X-Desktop-Verified",
                 "http-request set-var(txn.on_demo) int(1) if demo_host")
        checked = 0
        for l in fe:
            if not (l.startswith("http-request ") or l.startswith("http-response ")):
                continue
            if l.startswith(safe) or l in infra:
                continue
            # Every other request rule carries !demo_host; every response rule carries the
            # request-phase txn.on_demo flag (a response rule cannot read the host header).
            self.assertTrue("!demo_host" in l or "txn.on_demo" in l,
                            f"desktop rule not scoped to the main host: {l}")
            checked += 1
        # The rate limiter, basic-auth check, failure counter, login/session/logout pages, the
        # next redirect, token deletion/injection and cookie issuing are all among the scoped rules.
        self.assertGreaterEqual(checked, 14)

    def test_failure_rate_counter_and_basic_check_skip_demo_hosts(self):
        fe = frontend(build(REAL, demos=True)[0])
        rate = next(l for l in fe if l.startswith("http-request deny deny_status 429"))
        self.assertIn("!demo_host", rate)
        basic = next(l for l in fe if l.startswith("http-request set-var(txn.aoe_login) http_auth"))
        self.assertIn("!demo_host", basic)
        inc = next(l for l in fe if l.startswith("http-request sc-inc-gpc0"))
        self.assertIn("!demo_host", inc)
        # Source tracking stays on for everyone; forwarded headers reach the gateway too.
        self.assertTrue(any(l == "http-request track-sc0 src" for l in fe))
        self.assertTrue(any(l == "http-request set-header X-Forwarded-For %[src]" for l in fe))

    def test_login_session_logout_next_and_cookie_issuing_scoped(self):
        fe = frontend(build(REAL, demos=True)[0])
        # Static login/session/logout pages, the next redirect, the "wrong password" 401, and
        # the inbound Authorization deletion are request rules scoped with !demo_host.
        for marker, needle in (("http-request return status 200", "login.html"),
                               ("http-request return status 204", "login_api"),
                               ("http-request return status 401", "Wrong username or password"),
                               ("http-request return status 401", "Sign in at /login"),
                               ("http-request return status 302", "/logout"),
                               ("http-request redirect location \"/login?next", "next"),
                               ("http-request del-header Authorization", "")):
            lines = [l for l in fe if l.startswith(marker) and needle in l]
            self.assertTrue(lines, f"missing {marker} / {needle}")
            for l in lines:
                self.assertIn("!demo_host", l, l)
        # The response Set-Cookie that issues the session is a response rule, scoped by the flag.
        issue = next(l for l in fe if l.startswith("http-response set-header Set-Cookie"))
        self.assertIn("!{ var(txn.on_demo) -m bool }", issue)

    def test_logout_clears_site_data_and_keeps_cookie_removal(self):
        fe = frontend(build(REAL, demos=True)[0])
        logout = next(l for l in fe if l.startswith("http-request return status 302") and "/logout" in l)
        # The spec needs a quoted string: the header reads Clear-Site-Data: "cookies".
        self.assertIn('Clear-Site-Data "\\"cookies\\""', logout)
        self.assertIn("Max-Age=0", logout)         # existing cookie removal preserved
        self.assertIn("!demo_host", logout)
        # No other path gains Clear-Site-Data.
        self.assertEqual(sum("Clear-Site-Data" in l for l in fe), 1)

    def test_main_host_login_session_still_issues_the_cookie(self):
        # The signed-in login-session rule keeps working on the main host: only !demo_host was
        # added, its signed_in condition is untouched.
        fe = frontend(build(REAL, demos=True)[0])
        issue = next(l for l in fe if l.startswith("http-request return status 204"))
        self.assertIn("login_api METH_POST signed_in !demo_host", issue)

    def test_demo_path_scrub_and_cross_origin_block(self):
        fe = frontend(build(REAL, demos=True)[0])
        self.assertIn("http-request del-header X-Desktop-Verified", fe)
        self.assertIn("http-request del-header Authorization if !demo_host demo_path", fe)
        self.assertIn("http-request del-header Cookie if !demo_host demo_path", fe)
        self.assertIn("http-request set-header X-Desktop-Verified 1 if !demo_host demo_path", fe)
        self.assertTrue(any(l.startswith("http-request deny") and "demo_origin" in l and "!demo_host" in l for l in fe))
        allow = next(l for l in fe if l.startswith("http-request deny unless") and "hdr(host)" in l)
        self.assertTrue(allow.endswith("|| demo_host"))

    def test_routes_and_gateway_backend(self):
        cand, _ = build(REAL, demos=True)
        fe = frontend(cand)
        uses = [l for l in fe if l.startswith("use_backend ")]
        self.assertEqual(uses[:2], ["use_backend demo_gateway if demo_host",
                                     "use_backend demo_gateway if !demo_host demo_path"])
        gw = cand[cand.index("\nbackend demo_gateway\n"):]
        self.assertIn("server local 127.0.0.1:8091 check inter 5s", gw)
        self.assertIn("option httpchk GET /healthz", gw)
        self.assertNotIn("del-header Authorization", gw)

    def test_idempotent_on_the_real_shape(self):
        cand, _ = build(REAL, demos=True)
        again, _ = build(cand, demos=True)
        self.assertEqual(again, cand)


NAV = ("http-request set-header Sec-Fetch-Dest document if !demo_host demo_path METH_GET "
       "{ req.hdr_cnt(sec-fetch-mode) eq 1 } { req.hdr(sec-fetch-mode) -m str navigate } "
       "{ req.hdr_cnt(sec-fetch-dest) eq 1 } { req.hdr(sec-fetch-dest) -m str empty }")


class DemoNavigation(unittest.TestCase):
    """A service worker's re-fetched navigation (navigate + empty) reaches the gateway as a document."""

    def assert_nav(self, cfg):
        fe = frontend(cfg)
        self.assertEqual(sum("sec-fetch-dest document" in l.lower() for l in fe), 1)
        i = fe.index(NAV)
        self.assertEqual(fe[i - 1], "http-request set-header X-Desktop-Verified 1 if !demo_host demo_path")
        self.assertIn("    " + NAV + "\n", cfg)
        self.assertNotIn("Sec-Fetch", cfg[cfg.index("\nbackend demo_gateway\n"):])

    def test_fresh_build_and_idempotent(self):
        for config in (LIVE, REAL):
            cand, test = build(config, demos=True)
            self.assert_nav(cand)
            self.assert_nav(test)
            self.assertEqual(build(cand, demos=True)[0], cand)

    def test_no_demos_has_no_rewrite(self):
        cand, _ = build(REAL)
        self.assertNotIn("Sec-Fetch-Dest document", cand)

    def test_adds_to_an_existing_demo_config(self):
        cand, _ = build(REAL, demos=True)
        old = cand.replace("    " + NAV + "\n", "")
        self.assertNotEqual(old, cand)
        self.assertEqual(build(old, demos=True)[0], cand)

    def test_refuses_mutated_duplicate_or_misplaced(self):
        cand, _ = build(REAL, demos=True)
        line = "    " + NAV + "\n"
        verified = "    http-request set-header X-Desktop-Verified 1 if !demo_host demo_path\n"
        bad = {
            "mutated": cand.replace(line, line.replace("-m str empty", "-m found")),
            "duplicate": cand.replace(line, line + line),
            "misplaced": cand.replace(verified + line, line + verified),
            "on demo hosts": cand.replace(line, line.replace("if !demo_host ", "if demo_host ")),
            "extra rewrite": cand.replace(line, line + "    http-request del-header Sec-Fetch-Mode if !demo_host demo_path\n"),
        }
        for what, cfg in bad.items():
            self.assertNotEqual(cfg, cand, what)
            with self.assertRaises(subprocess.CalledProcessError, msg=what):
                build(cfg, demos=True)


HOME = ('http-request redirect location "/desktop#/" code 302 if METH_GET { path / } !{ query -m found } '
        '{ req.hdr(sec-fetch-mode) -m str navigate } !{ req.hdr(sec-fetch-dest) -m str iframe frame } '
        '{ nbsrv(desk_platform) gt 0 }')
# The rule as earlier builds wrote it: a desk_plain=1 cookie, which the desktop page set in the
# installed app and the browser then sent from every tab, also skipped the desktop.
LEGACY_HOME = HOME.replace(" { nbsrv(", " !{ req.cook(desk_plain) -m str 1 } { nbsrv(")


class HomeRedirect(unittest.TestCase):
    """A top-level browser navigation to "/" gets the desktop, whatever cookies it carries."""

    def homes(self, cfg):
        return [l for l in frontend(cfg) if l.startswith('http-request redirect location "/desktop#/"')]

    def test_no_cookie_skips_the_desktop(self):
        for config in (LIVE, REAL):
            for demos in (False, True):
                for cfg in build(config, demos):
                    self.assertEqual(self.homes(cfg), [HOME + (" !demo_host" if demos else "")])
                    self.assertNotIn("desk_plain", cfg)

    def test_migrates_the_cookie_rule_of_an_earlier_build(self):
        # The installed frontend as it was, before any rebuild.
        legacy_real = REAL.replace("    " + HOME + "\n", "    " + LEGACY_HOME + "\n")
        self.assertNotEqual(legacy_real, REAL)
        for demos in (False, True):
            scope = " !demo_host" if demos else ""
            self.assertEqual(build(legacy_real, demos)[0], build(REAL, demos)[0])
            # An earlier build's own output. With --demos its rule already ends in !demo_host.
            for config in (LIVE, REAL):
                cand = build(config, demos)[0]
                old = cand.replace("    " + HOME + scope + "\n", "    " + LEGACY_HOME + scope + "\n")
                self.assertEqual(old.count("desk_plain"), 1)
                migrated, test = build(old, demos)
                self.assertEqual(migrated, cand)
                self.assertEqual(self.homes(test), [HOME + scope])
        # An earlier default build, built with --demos for the first time.
        plain = build(REAL)[0]
        old = plain.replace("    " + HOME + "\n", "    " + LEGACY_HOME + "\n")
        self.assertEqual(build(old, demos=True)[0], build(plain, demos=True)[0])

    def test_refuses_a_home_rule_it_did_not_write(self):
        # Only the exact earlier rule is replaced. Another cookie test, a second rule, or an
        # earlier rule that lost the main-host scope of a --demos build stops the build.
        for demos in (False, True):
            cand = build(REAL, demos)[0]
            scope = " !demo_host" if demos else ""
            line, legacy = "    " + HOME + scope + "\n", "    " + LEGACY_HOME + scope + "\n"
            bad = {
                "another cookie test": line.replace(" { nbsrv(", " !{ req.cook(desk_plain) -m found } { nbsrv("),
                "a cookie test after it": line.replace(scope + "\n", " !{ req.cook(desk_plain) -m str 1 }" + scope + "\n"),
                "the earlier rule twice": legacy + legacy,
                "the earlier and the current rule": legacy + line,
            }
            if demos:
                bad["the earlier rule without !demo_host"] = "    " + LEGACY_HOME + "\n"
            for what, rule in bad.items():
                self.assertEqual(cand.count(line), 1, what)
                with self.assertRaises(subprocess.CalledProcessError, msg=what) as err:
                    build(cand.replace(line, rule), demos)
                self.assertIn("home redirect", err.exception.stderr, what)


@unittest.skipUnless(HAPROXY, "haproxy not installed")
class HaproxyAccepts(unittest.TestCase):
    """The real HAProxy parses the generated candidate and test configs (regex ACLs included)."""

    def _stage(self, tmp, cfg):
        """Point the config's external files at readable throwaway ones and drop the errorfile."""
        fake = pathlib.Path(tmp)
        crt, key = fake / "c.crt", fake / "c.key"
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-keyout", str(key),
                        "-out", str(crt), "-days", "1", "-nodes", "-subj", "/CN=test"],
                       check=True, capture_output=True)
        pem = fake / "site.pem"
        pem.write_text(crt.read_text() + key.read_text())
        (fake / "login.html").write_text("<!doctype html><title>login</title>")
        for name in ("session.map", "cookie.map", "bootstrap.map"):
            (fake / name).write_text("")
        for a, b in (("/etc/haproxy/certs/site.pem", str(pem)),
                     ("/etc/haproxy/aoe/demos.pem", str(pem)),
                     ("/etc/haproxy/aoe/login.html", str(fake / "login.html")),
                     ("/etc/haproxy/aoe/session.map", str(fake / "session.map")),
                     ("/etc/haproxy/aoe/cookie.map", str(fake / "cookie.map")),
                     ("/etc/haproxy/aoe/bootstrap.map", str(fake / "bootstrap.map"))):
            cfg = cfg.replace(a, b)
        cfg = re.sub(r"(?m)^\s*errorfile .*\n", "", cfg)
        path = fake / "haproxy.cfg"
        path.write_text(cfg)
        return path

    def test_candidate_and_test_parse(self):
        with tempfile.TemporaryDirectory() as tmp:
            for base in (LIVE, REAL):
                cand, test = build(base, demos=True, out=pathlib.Path(tmp) / "out")
                for name, cfg in (("candidate", cand), ("test", test)):
                    sub = tempfile.mkdtemp(dir=tmp)
                    path = self._stage(sub, cfg)
                    r = subprocess.run([HAPROXY, "-c", "-f", str(path)], capture_output=True, text=True)
                    self.assertEqual(r.returncode, 0, f"{name}: {r.stderr}\n{r.stdout}")


if __name__ == "__main__":
    unittest.main()
