"""Dev-only static server for the client: serves client/dist and injects the engine URL,
token and a service JWT for the browser player. Never used in production."""
import http.server, functools, json, os, sys, urllib.parse, urllib.request, urllib.error

ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "dist")
PORT = int(sys.argv[1]) if len(sys.argv) > 1 else 8099
CONFIG = json.loads(os.environ["UTTT_WEB_CONFIG"])

class Handler(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *args, **kwargs):
        super().__init__(*args, directory=ROOT, **kwargs)

    def do_GET(self):
        path = self.path.split("?")[0]
        if path in ("/", "/index.html", "/oauth/callback"):
            with open(os.path.join(ROOT, "index.html"), "rb") as f:
                html = f.read().decode()
            inject = "<script>window.__UTTT__ = %s;</script>" % json.dumps(CONFIG)
            html = html.replace("</head>", inject + "\n</head>")
            body = html.encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        super().do_GET()

    def do_POST(self):
        # Forward token minting to the deployed appview, so a local page exercises the same
        # path production does (only the identity is faked, via devToken).
        if self.path.split("?")[0] == "/api/rivet-token":
            upstream = "https://uttt.wickd.xyz/api/rivet-token"
            req = urllib.request.Request(upstream, data=b"", method="POST",
                                         headers={"Content-Type": "application/json"})
            try:
                with urllib.request.urlopen(req, timeout=20) as r:
                    body, status = r.read(), r.status
            except urllib.error.HTTPError as e:
                body, status = e.read(), e.code
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self.send_error(404)

    def log_message(self, *args):
        pass

print(f"dev server on http://127.0.0.1:{PORT} serving {ROOT}", flush=True)
http.server.ThreadingHTTPServer(("127.0.0.1", PORT), Handler).serve_forever()
