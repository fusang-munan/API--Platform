#!/usr/bin/env python3
"""Exercise the release public probe against a real verified TLS listener."""

import http.server
import json
import os
from pathlib import Path
import ssl
import subprocess
import sys
import tempfile
import threading


RELEASE = "0123456789012345678901234567890123456789-test0001"
STATE = {"mode": "healthy", "paths": []}


class Endpoint(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        STATE["paths"].append(self.path)
        if self.path.startswith("/health/ready?"):
            status = 200
            body = {
                "status": "ok",
                "checks": {"postgres": "ok", "redis": "ok", "schema": "ok"},
                "release": RELEASE,
            }
        elif self.path == "/v1/models":
            mode = STATE["mode"]
            if mode == "gateway-unavailable":
                status, body = 503, {"error": {"code": "dependency_unavailable"}}
            elif mode == "malformed-authentication":
                status, body = 401, {"error": {"message": "proxy rejected request"}}
            elif mode == "unexpected-success":
                status, body = 200, {"object": "list", "data": []}
            else:
                status = 401
                body = {
                    "error": {
                        "message": "fixture authentication error",
                        "type": "authentication_error",
                        "param": None,
                        "code": "invalid_api_key",
                    }
                }
        else:
            status, body = 404, {}
        payload = json.dumps(body).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)


def run_probe(repo, origin, certificate, trust=True):
    script = """
sleep() { :; }
source scripts/production-release.sh
wait_for_release "$TEST_ORIGIN" https "$TEST_RELEASE"
"""
    env = os.environ.copy()
    env.update(TEST_ORIGIN=origin, TEST_RELEASE=RELEASE)
    if trust:
        env["CURL_CA_BUNDLE"] = str(certificate)
    else:
        env.pop("CURL_CA_BUNDLE", None)
    return subprocess.run(
        ["bash", "-c", script],
        cwd=repo,
        env=env,
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        timeout=20,
    )


def main():
    repo = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
    with tempfile.TemporaryDirectory(prefix="nebula-public-probe-") as directory:
        certificate = Path(directory, "certificate.pem")
        key = Path(directory, "key.pem")
        subprocess.run(
            [
                "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                "-subj", "/CN=127.0.0.1",
                "-addext", "subjectAltName=IP:127.0.0.1",
                "-keyout", str(key), "-out", str(certificate),
            ],
            check=True,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Endpoint)
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(certificate, key)
        server.socket = context.wrap_socket(server.socket, server_side=True)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            origin = f"https://127.0.0.1:{server.server_port}"
            for mode, should_pass in [
                ("healthy", True),
                ("gateway-unavailable", False),
                ("malformed-authentication", False),
                ("unexpected-success", False),
            ]:
                STATE["mode"] = mode
                STATE["paths"].clear()
                result = run_probe(repo, origin, certificate)
                passed = result.returncode == 0
                if passed != should_pass:
                    raise SystemExit(
                        f"{mode}: probe return code {result.returncode}, expected "
                        f"{'success' if should_pass else 'failure'}\n"
                        f"{result.stdout}{result.stderr}"
                    )
                if not any(path.startswith("/health/ready?") for path in STATE["paths"]):
                    raise SystemExit(f"{mode}: readiness path was not requested")
                if "/v1/models" not in STATE["paths"]:
                    raise SystemExit(f"{mode}: business path was not requested")
            STATE["mode"] = "healthy"
            untrusted = run_probe(repo, origin, certificate, trust=False)
            if untrusted.returncode == 0:
                raise SystemExit("certificate validation was not enforced")
            print("Public probe accepted standard 401 and rejected 503, malformed 401, 200 and an untrusted certificate")
        finally:
            server.shutdown()
            thread.join()


if __name__ == "__main__":
    main()
