#!/usr/bin/env python3
"""Loopback static console; optional fixed-upstream HTTPS proxy with explicit CA.

No credentials are read from disk. The browser supplies memory-only bearer tokens.
The static-only container never proxies any API path.
"""
import argparse
import http.client
import http.server
import pathlib
import ssl
import urllib.parse

parser = argparse.ArgumentParser()
parser.add_argument('--assets', default='internal/control/console')
parser.add_argument('--port', type=int, default=4173)
parser.add_argument('--bind', default='127.0.0.1')
parser.add_argument('--upstream', default='')
parser.add_argument('--ca')
args = parser.parse_args()
root = pathlib.Path(args.assets).resolve()
upstream = urllib.parse.urlsplit(args.upstream)
if args.upstream and (upstream.scheme != 'https' or upstream.hostname != '127.0.0.1' or not args.ca or args.bind != '127.0.0.1'):
    parser.error('Connected proxy requires loopback HTTPS upstream, loopback bind, and explicit --ca')
context = ssl.create_default_context(cafile=args.ca) if args.upstream else None
if context:
    context.minimum_version = ssl.TLSVersion.TLSv1_3

class Handler(http.server.BaseHTTPRequestHandler):
    server_version = 'RookletConsole'
    def log_message(self, *_):
        pass  # Never log paths, payloads or bearer headers.

    def send(self, status, data, content_type='application/json'):
        self.send_response(status)
        self.send_header('Content-Type', content_type)
        self.send_header('Content-Length', str(len(data)))
        self.send_header('Cache-Control', 'no-store')
        self.send_header('X-Content-Type-Options', 'nosniff')
        self.send_header('Content-Security-Policy', "default-src 'self'; script-src 'self'; style-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
        self.end_headers()
        try:
            self.wfile.write(data)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def handle_request(self):
        allowed_hosts = {f'127.0.0.1:{args.port}', f'localhost:{args.port}'}
        # Container maps host port 4173 to the same internal port.
        host = self.headers.get('Host', '')
        if host not in allowed_hosts:
            self.send(403, b'{"error":"host_denied"}'); return
        origin = self.headers.get('Origin')
        if origin and origin not in {f'http://{host}', f'https://{host}'}:
            self.send(403, b'{"error":"origin_denied"}'); return
        path = urllib.parse.urlsplit(self.path)
        if path.scheme or path.netloc:
            self.send(400, b'{"error":"invalid_path"}'); return
        if path.path.startswith('/v1/'):
            if not context:
                self.send(404, b'{"error":"walkthrough_has_no_backend"}'); return
            try:
                length = int(self.headers.get('Content-Length', '0'))
                if length < 0 or length > 10 * 1024 * 1024:
                    self.send(413, b'{"error":"body_too_large"}'); return
                data = self.rfile.read(length)
                headers = {key: self.headers[key] for key in ['Authorization','Content-Type','X-Tenant-ID','X-Project-ID','Idempotency-Key'] if key in self.headers}
                conn = http.client.HTTPSConnection(upstream.hostname, upstream.port or 443, context=context, timeout=35)
                try:
                    conn.request(self.command, self.path, body=data if length else None, headers=headers)
                    response = conn.getresponse()
                    body = response.read(2 * 1024 * 1024 + 1)
                    if len(body) > 2 * 1024 * 1024 or 300 <= response.status < 400:
                        self.send(502, b'{"error":"execution_outcome_unknown"}'); return
                    self.send(response.status, body, response.getheader('Content-Type', 'application/json'))
                finally:
                    conn.close()
            except (ValueError, OSError, http.client.HTTPException):
                self.send(502, b'{"error":"execution_outcome_unknown"}')
            return
        if self.command != 'GET':
            self.send(405, b'{"error":"method_not_allowed"}'); return
        name = 'index.html' if path.path in ['/', '/console/', '/console/index.html'] else path.path.removeprefix('/console/')
        if name not in ['index.html','app.js','index.css']:
            self.send(404, b'{"error":"not_found"}'); return
        content_type = {'html':'text/html; charset=utf-8','js':'text/javascript','css':'text/css'}[name.rsplit('.',1)[1]]
        self.send(200, (root / name).read_bytes(), content_type)

    do_GET = do_POST = do_PUT = do_DELETE = handle_request

server = http.server.ThreadingHTTPServer((args.bind, args.port), Handler)
print(f'Console listening on {args.bind}:{args.port}; mode={"connected proxy" if context else "static walkthrough"}', flush=True)
server.serve_forever()
