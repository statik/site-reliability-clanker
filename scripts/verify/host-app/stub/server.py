"""The stub application of scripts/verify/host-app-check.sh, the unit ledger.service.

It answers like Posit Connect on 127.0.0.1:3939: /__ping__ always, the public settings and
the creation of users only with a valid licence (402 without one). A licence is a file
*.lic in the data directory with the line valid-licence, or a key that its licence manager
activated. The first user needs no API key; it is stored with the SHA-256 of its password.
"""

import hashlib
import http.server
import json
import pathlib

DATA = pathlib.Path("/var/lib/ledger")
KEY = pathlib.Path("/var/lib/ledger-licence/key")
USERS = DATA / "users.json"


def licensed():
    files = [f for f in DATA.glob("*.lic") if "valid-licence" in f.read_text()]
    return bool(files) or KEY.is_file()


def users():
    return json.loads(USERS.read_text()) if USERS.is_file() else []


class Connect(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def answer(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path == "/__ping__":
            self.answer(200, {})
        elif self.path != "/__api__/v1/server_settings/public":
            self.answer(404, {})
        elif not licensed():
            self.answer(402, {"error": "no valid licence"})
        else:
            self.answer(200, {"self_registration": not users()})

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", "0"))))
        if self.path != "/__api__/v1/users":
            self.answer(404, {})
        elif not licensed():
            self.answer(402, {"error": "no valid licence"})
        elif users():
            self.answer(401, {"error": "an API key is needed"})
        else:
            digest = hashlib.sha256(body["password"].encode()).hexdigest()
            USERS.write_text(json.dumps([{"username": body["username"], "sha256": digest}]))
            self.answer(201, {"username": body["username"]})


http.server.ThreadingHTTPServer(("127.0.0.1", 3939), Connect).serve_forever()
