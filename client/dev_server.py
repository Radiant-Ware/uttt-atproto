"""Dev-only static server for the client: serves client/dist and injects the engine URL,
token and a service JWT for the browser player. Never used in production."""
import http.server, functools, json, os, sys, urllib.parse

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

    def log_message(self, *args):
        pass

print(f"dev server on http://127.0.0.1:{PORT} serving {ROOT}", flush=True)
http.server.ThreadingHTTPServer(("127.0.0.1", PORT), Handler).serve_forever()
