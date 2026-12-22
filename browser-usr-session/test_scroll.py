"""Run with xvfb-run in a test scope with Python Pillow and the installed Chromium bundle."""
import http.client
import http.server
import io
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import tempfile
import threading
import time
import unittest

from PIL import Image

BUNDLE = Path("/usr/local/lib/browser-usr-session")
CLIENT = "a" * 32
PAGE = b"""<!doctype html><style>
body { margin:0; background:#102040; height:5000px }
header { position:fixed; top:0; width:100%; height:50px; background:lime }
aside { position:fixed; top:80px; width:200px; height:400px; overflow:auto }
aside div { height:3000px }
button { position:fixed; right:20px; bottom:0; width:80px; height:60px; background:red }
</style><header></header><aside><div></div></aside><button></button><output></output>
<script>
const aside=document.querySelector('aside');
let clicked=0;
function report(){
  document.querySelector('output').textContent=[innerWidth,innerHeight,scrollY,aside.scrollTop,clicked].join(',');
}
addEventListener('scroll',report);
addEventListener('resize',report);
aside.onscroll=report;
document.querySelector('button').onclick=()=>{clicked++;report()};
report();
</script>"""


class Fixture(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.end_headers()
        self.wfile.write(PAGE)

    def log_message(self, *args):
        pass


class ScrollTest(unittest.TestCase):
    def setUp(self):
        # Use a brand new home and a private listening socket, never the real daemon.
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        for name in ("chrome", "node_modules"):
            (root / name).symlink_to(BUNDLE / name)
        shutil.copyfile(Path(__file__).with_name("server.cjs"), root / "server.cjs")
        self.path = str(root / "browser.sock")
        with socket.socket(socket.AF_UNIX) as listener:
            listener.bind(self.path)
            listener.listen()
            fd = listener.fileno()
            proc = subprocess.Popen(
                ["sh", "-c", f"exec node server.cjs 4<&{fd}"], pass_fds=(fd,),
                cwd=root, env=dict(os.environ, HOME=tmp.name))
            self.addCleanup(proc.wait, timeout=10)
            self.addCleanup(proc.terminate)
        site = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Fixture)
        self.addCleanup(site.server_close)
        threading.Thread(target=site.serve_forever, daemon=True).start()
        self.addCleanup(site.shutdown)
        self.url = f"http://127.0.0.1:{site.server_port}/"
        self.call("create")

    def call(self, op, **args):
        conn = http.client.HTTPConnection("localhost")
        conn.sock = socket.socket(socket.AF_UNIX)
        conn.sock.settimeout(10)
        conn.sock.connect(self.path)
        stream = op == "stream"
        conn.request("POST", "/stream" if stream else "/desktop",
                     json.dumps(dict(op=op, profile="test", client=CLIENT, **args)))
        r = conn.getresponse()
        if stream and r.getheader("Content-Type") == "application/octet-stream":
            self.addCleanup(conn.close)
            self.addCleanup(r.close)
            return r
        with r:
            data = json.load(r)
        conn.close()
        self.assertNotIn("error", data)
        return data

    def frame(self, stream, size):
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            length = int.from_bytes(stream.read(4), "big")
            self.assertTrue(0 < length <= 16 << 20)
            data = stream.read(length)
            if data[0] == 255:
                image = Image.open(io.BytesIO(data))
                self.assertEqual(image.size, size)
                return image
        self.fail("missing screencast frame")

    def wait_for(self, expected):
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            text = self.call("read")["text"].strip()
            if text == expected:
                return
            time.sleep(.05)
        self.assertEqual(text, expected)

    def test_live_scroll(self):
        for w, h, ratio, size in [(2000, 863, 2, (2560, 1105)), (980, 625, 2, (1960, 1250)),
                                  (1280, 800, 1, (1280, 800))]:
            with self.subTest(size=size):
                stream = self.call("stream", width=w, height=h, scale=ratio)
                self.frame(stream, size)
                self.call("navigate", url=self.url)
                self.wait_for(f"{w},{h},0,0,0")
                self.call("scroll", x=260, y=230, delta=400)
                self.wait_for(f"{w},{h},400,0,0")
                self.call("scroll", x=175, y=230, delta=180)
                self.wait_for(f"{w},{h},400,180,0")
                self.call("click", x=w-60, y=h-30)
                self.wait_for(f"{w},{h},400,180,1")
                # Renew while scrolled. Old document-anchored captures have a
                # blank band at the top and omit the bottom-right button.
                with self.call("stream", width=w, height=h, scale=ratio) as renewed:
                    img = self.frame(renewed, size)
                    header = img.getpixel((size[0]//2, 20))
                    point = (round((w-60)*size[0]/w), round((h-30)*size[1]/h))
                    button = img.getpixel(point)
                    self.assertGreater(header[1] - header[0], 180, header)
                    self.assertGreater(button[0] - button[1], 180, button)
                    self.call("scroll", x=260, y=230, delta=-300)
                    self.wait_for(f"{w},{h},100,180,1")
                stream.close()


if __name__ == "__main__":
    unittest.main()
