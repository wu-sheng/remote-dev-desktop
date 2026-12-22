#!/usr/bin/env python3
"""Serve selected static files on loopback and reconnect an existing desktop site."""

import argparse
import http.client
import json
import mimetypes
import os
from pathlib import Path
import shutil
import socket
import stat
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import unquote, urlsplit


class Files(BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_file(True)

    def do_HEAD(self):
        self.send_file(False)

    def send_file(self, body):
        path = unquote(urlsplit(self.path).path)
        if path == "/":
            path = "/index.html"
        if path not in self.server.files:
            return self.send_error(404)
        try:
            fd = os.open(path[1:], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        except OSError:
            return self.send_error(404)
        with os.fdopen(fd, "rb") as src:
            info = os.fstat(fd)
            if not stat.S_ISREG(info.st_mode):
                return self.send_error(404)
            self.send_response(200)
            self.send_header("Content-Type", mimetypes.guess_type(path)[0] or "application/octet-stream")
            self.send_header("Content-Length", str(info.st_size))
            self.send_header("Cache-Control", "no-cache")
            self.send_header("X-Content-Type-Options", "nosniff")
            self.end_headers()
            if body:
                shutil.copyfileobj(src, self.wfile)

    def log_message(self, *args):
        pass  # Keep request paths and query strings out of the journal.


def control(method, args, data=None):
    conn = http.client.HTTPConnection("localhost", timeout=5)
    try:
        conn.sock = socket.socket(socket.AF_UNIX)
        conn.sock.settimeout(5)
        conn.sock.connect(os.path.join(os.environ["XDG_RUNTIME_DIR"], "remote-dev-desktop/demo.sock"))
        conn.request(method, "/demos", json.dumps(data) if data else None,
                     {"Content-Type": "application/json", "X-Demo-Session": args.session})
        response = conn.getresponse()
        return response.status, response.read()
    finally:
        conn.close()


def reconnect(args, inode):
    # A service and the gateway may start together at boot. Retry outages only.
    # A missing or replaced publication must stay unpublished.
    while True:
        try:
            status, body = control("GET", args)
            if status == 200:
                site = next((d for d in json.loads(body)["demos"] if d["id"] == args.id), None)
                if not site or site["session"] != args.session or site["port"] != args.port or \
                        site["root"] != os.getcwd() or site.get("environment"):
                    print("No matching publication. Serving only on loopback.", flush=True)
                    return
                data = {key: site[key] for key in ("name", "port", "session", "session_name", "root", "branch")}
                data.update(resume_id=args.id, listener_inode=inode)
                status, _ = control("POST", args, data)
                if status == 200:
                    print("Reconnected published site.", flush=True)
                    return
            if status < 500:
                print(f"Gateway refused reconnect (HTTP {status}). Serving only on loopback.", file=sys.stderr)
                return
        except (OSError, http.client.HTTPException):
            pass
        time.sleep(3)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--id", required=True)
    parser.add_argument("--session", required=True)
    parser.add_argument("--port", type=int, required=True)
    parser.add_argument("files", nargs="+", help="top-level file names relative to the working directory")
    args = parser.parse_args()
    if any(Path(f).name != f or f.startswith(".") for f in args.files):
        parser.error("only top-level non-hidden files are allowed")
    with ThreadingHTTPServer(("127.0.0.1", args.port), Files) as server:
        server.files = {"/" + f for f in args.files}
        inode = os.fstat(server.fileno()).st_ino
        threading.Thread(target=reconnect, args=(args, inode), daemon=True).start()
        server.serve_forever()


if __name__ == "__main__":
    main()
