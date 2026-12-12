#!/usr/bin/env python3
"""Checks deploy/aoe-demos-auth with a fake dig, a fake HTTPS connection and made-up credentials,
and deploy/52-aoe-haproxy-demos on throwaway certificates with a fake haproxy and systemctl.

Nothing reaches the network or /etc. Run: python3 -m unittest discover -s haproxy -p 'test_*.py'
"""
import contextlib
import http.client
import importlib.machinery
import importlib.util
import io
import json
import os
import pathlib
import re
import shlex
import shutil
import ssl
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.dont_write_bytecode = True  # no __pycache__ beside the hook
HOOK = pathlib.Path(__file__).resolve().parent.parent / "deploy" / "aoe-demos-auth"
_loader = importlib.machinery.SourceFileLoader("aoe_demos_auth", str(HOOK))
hook = importlib.util.module_from_spec(importlib.util.spec_from_loader(_loader.name, _loader))
_loader.exec_module(hook)

TOKEN = "A" * 20 + "b-_" + "9" * 20
OLD = "Z" * 43
SUB = "0a1b2c3d-0000-4000-8000-00000000abcd"
FULL = SUB + ".auth.acme-dns.io"
CREDS = {"username": "11111111-2222-4333-8444-555555555555", "password": "Pw0-_" * 8,
         "subdomain": SUB, "fulldomain": FULL, "allowfrom": []}
SECRETS = (CREDS["username"], CREDS["password"])
NS = "auth.acme-dns.io."

FAKE_DIG = """#!{python}
import json, os, sys
here = os.path.dirname(os.path.abspath(__file__))
args = sys.argv[1:]
with open(os.path.join(here, "calls.jsonl"), "a") as f:
    f.write(json.dumps({{"args": args, "env": dict(os.environ)}}) + "\\n")
cfg = json.load(open(os.path.join(here, "dig.json")))
qtype = args[args.index("-t") + 1]
answer = cfg[qtype]
if qtype == "TXT":
    server = next(a[1:] for a in args if a.startswith("@"))
    calls = [json.loads(line)["args"] for line in open(os.path.join(here, "calls.jsonl"))]
    n = sum(1 for c in calls if "@" + server in c)
    answer = answer.get(server, [[]])
    answer = answer[min(n, len(answer)) - 1]
print("\\n".join(answer))
sys.exit(cfg.get("rc", {{}}).get(qtype, 0))
"""


class FakeHTTPS:
    """Stands in for http.client.HTTPSConnection; refuses proxy tunnels."""

    def __init__(self, test, host, port=None, timeout=None, context=None):
        self.test = test
        self.call = {"host": host, "port": port, "timeout": timeout, "context": context}
        test.requests.append(self.call)

    def set_tunnel(self, *args, **kwargs):
        raise AssertionError("a proxy tunnel was set up")

    def request(self, method, url, body=None, headers=None):
        self.call.update(method=method, url=url, body=body, headers=dict(headers or {}))
        if self.test.http_error:
            raise self.test.http_error

    def getresponse(self):
        body = self.test.http_body
        if body is None:
            body = json.dumps({"txt": json.loads(self.call["body"])["txt"]}).encode()
        return mock.Mock(status=self.test.http_status, read=lambda n: body[:n])

    def close(self):
        self.call["closed"] = True


class DemoAuthHook(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = pathlib.Path(tmp.name)
        self.creds = self.dir / "acme-dns.json"
        self.write_creds(CREDS)
        self.dig = self.dir / "dig"
        self.dig.write_text(FAKE_DIG.format(python=sys.executable))
        self.dig.chmod(0o700)
        self.dns = {"CNAME": [FULL + "."], "NS": [NS], "TXT": {NS: [['"' + OLD + '"', '"' + TOKEN + '"']]}}
        self.requests, self.http_status, self.http_body, self.http_error = [], 200, None, None
        self.now, self.sleeps = 0.0, []

        def sleep(seconds):
            self.sleeps.append(seconds)
            self.now += seconds

        patcher = mock.patch.multiple(
            hook, CREDENTIALS=str(self.creds), ROOT_UID=os.getuid(), DIG=str(self.dig),
            HTTPSConnection=lambda *a, **k: FakeHTTPS(self, *a, **k),
            _sleep=sleep, _monotonic=lambda: self.now)
        patcher.start()
        self.addCleanup(patcher.stop)

    def write_creds(self, creds, mode=0o600):
        self.creds.write_text(creds if isinstance(creds, str) else json.dumps(creds))
        self.creds.chmod(mode)

    def dig_calls(self):
        log = self.dir / "calls.jsonl"
        return [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []

    def run_hook(self, domain="*.demo.remotedev.ws", token=TOKEN, **extra):
        (self.dir / "dig.json").write_text(json.dumps(self.dns))
        env = {"CERTBOT_DOMAIN": domain, "CERTBOT_VALIDATION": token, **extra}
        env = {k: v for k, v in env.items() if v is not None}
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            rc = hook.main(env)
        seen = out.getvalue() + err.getvalue() + json.dumps(self.dig_calls())
        for secret in SECRETS:
            self.assertNotIn(secret, seen, "a credential reached the output or dig")
        return rc, out.getvalue(), err.getvalue()

    def assert_fails(self, message, *, touched_dns=False, **kwargs):
        rc, out, err = self.run_hook(**kwargs)
        self.assertEqual((rc, out), (1, ""))
        self.assertIn(message, err)
        if not touched_dns:
            self.assertEqual(self.dig_calls(), [])
            self.assertEqual(self.requests, [])
        return err

    def test_updates_acme_dns_and_waits_for_the_new_txt(self):
        self.dns["TXT"][NS] = [['"' + OLD + '"'], ['"' + OLD + '"'], ['"' + OLD + '"', '"' + TOKEN + '"']]
        proxies = {k: "http://user:proxysecret@proxy.invalid:3128"
                   for k in ("HTTPS_PROXY", "https_proxy", "ALL_PROXY")}
        with mock.patch.dict(os.environ, proxies):
            rc, out, err = self.run_hook(CERTBOT_IDENTIFIER="*.demo.remotedev.ws", **proxies)
        self.assertEqual((rc, err), (0, ""))
        self.assertIn("seen on 1 authoritative server", out)
        [req] = self.requests
        self.assertEqual((req["host"], req["port"], req["method"], req["url"]),
                         ("auth.acme-dns.io", 443, "POST", "/update"))
        self.assertLessEqual(req["timeout"], 30)
        self.assertEqual(json.loads(req["body"]), {"subdomain": SUB, "txt": TOKEN})
        self.assertEqual((req["headers"]["X-Api-User"], req["headers"]["X-Api-Key"]), SECRETS)
        self.assertEqual(req["context"].verify_mode, ssl.CERT_REQUIRED)
        self.assertTrue(req["context"].check_hostname and req.get("closed"))
        calls = self.dig_calls()
        self.assertEqual([c["args"][c["args"].index("-t") + 1] for c in calls],
                         ["CNAME", "NS", "TXT", "TXT", "TXT"])
        self.assertIn("_acme-challenge.demo.remotedev.ws.", calls[0]["args"])
        for c in calls[2:]:
            self.assertIn("@" + NS, c["args"])
            self.assertIn("+norecurse", c["args"])
            self.assertIn(FULL + ".", c["args"])
        for c in calls:
            self.assertFalse({k for k in c["env"] if "PROXY" in k.upper() or k.startswith("CERTBOT")})
        self.assertEqual(self.sleeps, [hook.POLL, hook.POLL, hook.SETTLE])

    def test_settles_only_after_the_last_challenge(self):
        rc, _, _ = self.run_hook(domain="demo.remotedev.ws", CERTBOT_REMAINING_CHALLENGES="1")
        self.assertEqual((rc, self.sleeps), (0, []))
        rc, _, _ = self.run_hook(domain="demo.remotedev.ws", CERTBOT_REMAINING_CHALLENGES="0")
        self.assertEqual((rc, self.sleeps), (0, [hook.SETTLE]))

    def test_rejects_unexpected_names_and_values(self):
        for domain in (None, "", "example.com", "x.demo.remotedev.ws", "demo.remotedev.ws.",
                       "**.demo.remotedev.ws", "DEMO.remotedev.ws", "demo.remotedev.ws\n",
                       "demo.remotedev.ws.evil.test", "remotedev.ws"):
            with self.subTest(domain=domain):
                self.assert_fails("CERTBOT_DOMAIN is not set" if not domain else "unexpected domain",
                                  domain=domain)
        self.assert_fails("unexpected domain", CERTBOT_IDENTIFIER="other.example")
        for token in (None, "", TOKEN[:-1], TOKEN + "A", TOKEN[:-1] + "=", TOKEN[:-1] + "+",
                      TOKEN[:-1] + "/", TOKEN[:-1] + "\n", TOKEN[:-1] + "é", TOKEN[:-2] + "\r\n"):
            with self.subTest(token=token):
                self.assert_fails("CERTBOT_VALIDATION", token=token)

    def test_requires_a_private_root_owned_regular_credentials_file(self):
        self.write_creds(CREDS, 0o640)
        self.assert_fails("use mode 600")
        self.write_creds(CREDS)
        with mock.patch.object(hook, "ROOT_UID", os.getuid() + 1):
            self.assert_fails("not owned by root")
        link = self.dir / "link.json"
        link.symlink_to(self.creds)
        with mock.patch.object(hook, "CREDENTIALS", str(link)):
            self.assert_fails("symlink")
        fifo = self.dir / "fifo"
        os.mkfifo(fifo, 0o600)
        with mock.patch.object(hook, "CREDENTIALS", str(fifo)):
            self.assert_fails("not a regular file")
        with mock.patch.object(hook, "CREDENTIALS", str(self.dir / "missing.json")):
            self.assert_fails("ENOENT")

    def test_rejects_malformed_credentials(self):
        cases = {
            "not valid JSON": "{",
            "not a JSON object": "[]",
            "too large": json.dumps({**CREDS, "pad": "x" * 5000}),
            "password is missing": {k: v for k, v in CREDS.items() if k != "password"},
            "password is missing or malformed": {**CREDS, "password": CREDS["password"][:-1] + "\n"},
            "username is missing": {**CREDS, "username": CREDS["username"] + "\r\nX-Evil: 1"},
            "subdomain is missing": {**CREDS, "subdomain": "../" + SUB},
            "fulldomain": {**CREDS, "fulldomain": SUB + ".auth.example.test"},
        }
        for message, creds in cases.items():
            with self.subTest(message=message):
                self.write_creds(creds)
                self.assert_fails(message)

    def test_requires_the_delegation_cname(self):
        for cname, rc in (([], 0), (["other.auth.acme-dns.io."], 0), ([FULL + ".", "x.test."], 0),
                          ([";; connection timed out"], 9)):
            with self.subTest(cname=cname):
                self.dns["CNAME"] = cname
                self.dns["rc"] = {"CNAME": rc}
                (self.dir / "calls.jsonl").unlink(missing_ok=True)
                self.assert_fails("CNAME", touched_dns=True)
                self.assertEqual(self.requests, [])
        (self.dir / "calls.jsonl").unlink()
        with mock.patch.object(hook, "DIG", str(self.dir / "no-dig")):
            self.assert_fails("install dig")

    def test_update_failures_stop_without_leaking_or_redirecting(self):
        echo = json.dumps({"error": "forbidden", "key": CREDS["password"]}).encode()
        cases = [("HTTP 301", 301, b"", None), ("HTTP 401", 401, echo, None),
                 ("unexpected response", 200, b'{"txt": "' + OLD.encode() + b'"}', None),
                 ("unexpected response", 200, b"x" * 5000, None),
                 ("SSLCertVerificationError", 200, None,
                  ssl.SSLCertVerificationError("bad cert " + CREDS["password"])),
                 ("TimeoutError", 200, None, TimeoutError(CREDS["username"])),
                 ("unexpected ValueError", 200, None, ValueError(CREDS["password"]))]
        for message, status, body, error in cases:
            with self.subTest(message=message):
                self.requests.clear()
                (self.dir / "calls.jsonl").unlink(missing_ok=True)
                self.http_status, self.http_body, self.http_error = status, body, error
                self.assert_fails(message, touched_dns=True)
                self.assertEqual(len(self.requests), 1)
                self.assertTrue(self.requests[0].get("closed"))
                self.assertNotIn("TXT", json.dumps(self.dig_calls()))

    def test_fails_when_an_authoritative_server_never_shows_the_value(self):
        other = "ns2.acme-dns.io."
        self.dns["NS"] = [NS, other, "bad_name", "x"]
        self.dns["TXT"][other] = [['"' + OLD + '"']]
        self.assert_fails("missing on 1 of 2 authoritative servers", touched_dns=True)
        self.assertEqual(self.sleeps, [hook.POLL] * (hook.TXT_WAIT // hook.POLL))

    def test_falls_back_to_the_api_host_as_name_server(self):
        self.dns["NS"] = []
        rc, _, _ = self.run_hook()
        self.assertEqual(rc, 0)
        self.assertIn("@auth.acme-dns.io.", self.dig_calls()[-1]["args"])

    def test_safe_defaults_and_entry_point(self):
        context = hook.tls_context()
        self.assertEqual(context.verify_mode, ssl.CERT_REQUIRED)
        self.assertTrue(context.check_hostname)
        self.assertGreaterEqual(context.minimum_version, ssl.TLSVersion.TLSv1_2)
        self.assertEqual(HOOK.read_text().splitlines()[0], "#!/usr/bin/python3 -I")
        self.assertTrue(os.access(HOOK, os.X_OK), "the hook must be executable")
        done = subprocess.run([str(HOOK)], env={"PATH": "/usr/bin:/bin", "CERTBOT_DOMAIN": "example.com",
                                                "CERTBOT_VALIDATION": TOKEN},
                              capture_output=True, text=True, timeout=30)
        self.assertEqual((done.returncode, done.stdout), (1, ""))
        self.assertIn("unexpected domain", done.stderr)


DEPLOY_HOOK = HOOK.parent / "52-aoe-haproxy-demos"
FAKE_TOOL = """#!/bin/sh
here=$(dirname "$0")
name=$(basename "$0")
echo "$*" >> "$here/$name.calls"
[ "$name" != haproxy ] || cat "$here/out/demos.pem" > "$here/haproxy.saw"
exit "$(cat "$here/$name.rc" 2>/dev/null || echo 0)"
"""


@unittest.skipUnless(shutil.which("openssl"), "needs openssl")
class DeployHook(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = d = pathlib.Path(tmp.name)
        self.lineage, self.out = d / "live" / "aoe-demos", d / "out"
        self.lineage.mkdir(parents=True)
        self.out.mkdir(mode=0o700)
        for tool in ("haproxy", "systemctl"):
            (d / tool).write_text(FAKE_TOOL)
            (d / tool).chmod(0o700)
        values = {"LINEAGE": self.lineage, "DEST_DIR": self.out, "HAPROXY_CFG": d / "haproxy.cfg",
                  "OWNER": f"{os.getuid()}:{os.getgid()}", "OPENSSL": shutil.which("openssl"),
                  "HAPROXY": d / "haproxy", "SYSTEMCTL": d / "systemctl"}
        text = DEPLOY_HOOK.read_text()
        for name, value in values.items():
            text, n = re.subn(rf"^{name}=.*$", f"{name}={shlex.quote(str(value))}", text, flags=re.M)
            self.assertEqual(n, 1, name)
        self.script = d / "hook"
        self.script.write_text(text)

    def certify(self, san):
        subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256",
                        "-nodes", "-days", "2", "-subj", "/CN=test", "-addext", "subjectAltName=" + san,
                        "-keyout", str(self.lineage / "privkey.pem"), "-out", str(self.lineage / "fullchain.pem")],
                       check=True, capture_output=True, timeout=30)
        return (self.lineage / "fullchain.pem").read_bytes() + (self.lineage / "privkey.pem").read_bytes()

    def run_hook(self, lineage=None, haproxy_rc=0, systemctl_rc=0):
        (self.dir / "haproxy.rc").write_text(str(haproxy_rc))
        (self.dir / "systemctl.rc").write_text(str(systemctl_rc))
        env = {"PATH": "/usr/bin:/bin", "RENEWED_LINEAGE": str(lineage or self.lineage)}
        done = subprocess.run(["/bin/sh", str(self.script)], env=env, capture_output=True, text=True,
                              timeout=30, preexec_fn=lambda: os.umask(0o022))
        self.assertEqual(sorted(p.name for p in self.out.iterdir() if p.name != "demos.pem"), [],
                         "staged or backup files were left behind")
        return done

    def calls(self, tool):
        path = self.dir / (tool + ".calls")
        return path.read_text().splitlines() if path.exists() else []

    def install_old(self):
        (self.out / "demos.pem").write_bytes(b"old pem\n")
        (self.out / "demos.pem").chmod(0o600)

    def test_installs_the_wildcard_certificate_and_reloads(self):
        self.install_old()
        pem = self.certify("DNS:*.demo.remotedev.ws")
        done = self.run_hook()
        self.assertEqual(done.returncode, 0, done.stderr)
        dest = self.out / "demos.pem"
        self.assertEqual(dest.read_bytes(), pem)
        self.assertEqual(stat_mode(dest), 0o600)
        self.assertEqual(self.calls("haproxy"), [f"-c -q -f {self.dir / 'haproxy.cfg'}"])
        self.assertEqual((self.dir / "haproxy.saw").read_bytes(), pem)
        self.assertEqual(self.calls("systemctl"), ["reload haproxy.service"])

    def test_ignores_other_lineages(self):
        self.certify("DNS:*.demo.remotedev.ws")
        for lineage in ("/etc/letsencrypt/live/other", str(self.lineage) + "/"):
            self.assertEqual(self.run_hook(lineage=lineage).returncode, 0)
        self.assertEqual((list(self.out.iterdir()), self.calls("haproxy")), ([], []))

    def test_refuses_a_certificate_without_the_wildcard(self):
        self.install_old()
        self.certify("DNS:demo.remotedev.ws")
        done = self.run_hook()
        self.assertEqual(done.returncode, 1)
        self.assertIn("does not cover test.demo.remotedev.ws", done.stderr)
        self.assertEqual((self.out / "demos.pem").read_bytes(), b"old pem\n")
        self.assertEqual(self.calls("haproxy") + self.calls("systemctl"), [])

    def test_rolls_back_when_haproxy_rejects_the_config(self):
        self.install_old()
        self.certify("DNS:*.demo.remotedev.ws")
        done = self.run_hook(haproxy_rc=1)
        self.assertEqual(done.returncode, 1)
        self.assertIn("restored the previous", done.stderr)
        self.assertEqual((self.out / "demos.pem").read_bytes(), b"old pem\n")
        self.assertEqual(stat_mode(self.out / "demos.pem"), 0o600)
        self.assertEqual(self.calls("systemctl"), [])
        (self.out / "demos.pem").unlink()
        self.assertEqual(self.run_hook(haproxy_rc=1).returncode, 1)
        self.assertFalse((self.out / "demos.pem").exists())

    def test_reports_a_failed_reload(self):
        pem = self.certify("DNS:*.demo.remotedev.ws")
        done = self.run_hook(systemctl_rc=1)
        self.assertEqual(done.returncode, 1)
        self.assertIn("reloading HAProxy failed", done.stderr)
        self.assertEqual((self.out / "demos.pem").read_bytes(), pem)

    def test_installable_as_is(self):
        text = DEPLOY_HOOK.read_text()
        self.assertTrue(text.startswith("#!/bin/sh\n"))
        self.assertIn("\numask 077\n", text)
        self.assertTrue(os.access(DEPLOY_HOOK, os.X_OK), "the hook must be executable")


def stat_mode(path):
    return path.stat().st_mode & 0o777


class RealConnectionClass(unittest.TestCase):
    def test_uses_http_client_directly(self):
        # http.client neither follows redirects nor reads proxy settings from the environment.
        self.assertIs(hook.HTTPSConnection, http.client.HTTPSConnection)


if __name__ == "__main__":
    unittest.main()
