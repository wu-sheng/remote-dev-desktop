#!/usr/bin/env python3
"""Checks build-configs.py on a made-up config shaped like the live one (no secrets in it).

Run: python3 -m unittest discover -s haproxy -p 'test_*.py'
"""
import pathlib
import subprocess
import sys
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
BUILDER = HERE / "build-configs.py"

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


def build(config):
    """Run the builder on config; return (candidate, test config)."""
    with tempfile.TemporaryDirectory() as tmp:
        out = pathlib.Path(tmp) / "build"
        subprocess.run([sys.executable, "-I", str(BUILDER), str(out), "$6$testsalt$testhash"],
                       input=config, text=True, check=True, capture_output=True)
        return (out / "haproxy.cfg.candidate").read_text(), (out / "haproxy.cfg.test").read_text()


class BuildConfigs(unittest.TestCase):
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


if __name__ == "__main__":
    unittest.main()
