#!/usr/bin/env python3
"""Serve the disposable repo.git checkout over read-only smart HTTPS."""

import argparse
import http.client
import http.server
import io
import ssl
import subprocess
import urllib.parse
from pathlib import Path


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("--bind", required=True)
    args = parser.parse_args()
    root = args.directory.resolve()
    git_path = subprocess.check_output(["git", "--exec-path"], text=True).strip()
    backend = Path(git_path) / "git-http-backend"

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            self.serve_git("GET", "/repo.git/info/refs", "service=git-upload-pack")

        def do_POST(self):
            self.serve_git("POST", "/repo.git/git-upload-pack", "")

        def serve_git(self, method, expected_path, expected_query):
            target = urllib.parse.urlsplit(self.path)
            if (target.path, target.query) != (expected_path, expected_query):
                self.send_error(404)
                return
            try:
                count = int(self.headers.get("Content-Length", "0"))
            except ValueError:
                self.send_error(400)
                return
            if not 0 <= count <= 64 * 1024:
                self.send_error(413)
                return
            env = {
                "GIT_PROJECT_ROOT": str(root),
                "GIT_HTTP_EXPORT_ALL": "1",
                "GIT_CONFIG_NOSYSTEM": "1",
                "GIT_CONFIG_GLOBAL": "/dev/null",
                "REQUEST_METHOD": method,
                "PATH_INFO": target.path,
                "QUERY_STRING": target.query,
                "CONTENT_TYPE": self.headers.get("Content-Type", ""),
                "CONTENT_LENGTH": str(count),
                "HTTP_GIT_PROTOCOL": self.headers.get("Git-Protocol", ""),
                "REMOTE_ADDR": self.client_address[0],
            }
            result = subprocess.run(
                [backend], input=self.rfile.read(count), env=env,
                capture_output=True, timeout=15, check=False,
            )
            headers, sep, body = result.stdout.partition(b"\r\n\r\n")
            if not sep or result.returncode:
                self.send_error(502)
                return
            parsed = http.client.parse_headers(io.BytesIO(headers + sep))
            self.send_response(int(parsed.get("Status", "200").split()[0]))
            del parsed["Status"]
            for name, value in parsed.items():
                self.send_header(name, value)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    with http.server.ThreadingHTTPServer((args.bind, 0), Handler) as server:
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.load_cert_chain(root / "cert.pem", root / "key.pem")
        server.socket = tls.wrap_socket(server.socket, server_side=True)
        url = f"https://{args.bind}:{server.server_port}/repo.git"
        (root / "url").write_text(url + "\n", encoding="utf-8")
        server.serve_forever()


if __name__ == "__main__":
    main()
