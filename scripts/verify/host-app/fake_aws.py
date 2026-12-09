"""Stand-ins of AWS for scripts/verify/host-app-check.sh, inside the container.

- The instance metadata on http://169.254.169.254: an IMDSv2 token, the role of the
  instance and its fake keys.
- Systems Manager and a package server on https://127.0.0.1:443, which /etc/hosts names
  ssm.us-east-1.amazonaws.com and packages.example.com. GetParameter answers from the files
  below /srv/ssm (the name of the parameter is the path), and checks that curl signed the
  request with the fake key. GET /pool/<file> answers a file of /srv/pool.

Each request is one line of /srv/fake-aws.log, without a value.
"""

import http.server
import json
import pathlib
import ssl
import sys
import threading

TOKEN = "fake-imds-token"
ROLE = "clanker-test-env-ledger-host"
KEY_ID = "AKIAFAKEHOSTKEY00000"
SSM = pathlib.Path("/srv/ssm")
POOL = pathlib.Path("/srv/pool")
LOG = pathlib.Path("/srv/fake-aws.log")


def record(line):
    with LOG.open("a") as out:
        out.write(line + "\n")


class Metadata(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def answer(self, status, body):
        data = body.encode()
        self.send_response(status)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_PUT(self):
        record("imds PUT " + self.path)
        if self.path == "/latest/api/token":
            self.answer(200, TOKEN)
        else:
            self.answer(404, "")

    def do_GET(self):
        record("imds GET " + self.path)
        if self.headers.get("X-aws-ec2-metadata-token") != TOKEN:
            self.answer(401, "")
            return
        base = "/latest/meta-data/iam/security-credentials/"
        if self.path == base:
            self.answer(200, ROLE)
        elif self.path == base + ROLE:
            self.answer(200, json.dumps({"AccessKeyId": KEY_ID,
                                         "SecretAccessKey": "fake-secret",
                                         "Token": "fake-session-token"}))
        else:
            self.answer(404, "")


class Service(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def answer(self, status, body, kind="application/x-amz-json-1.1"):
        data = body if isinstance(body, bytes) else body.encode()
        self.send_response(status)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        record("https GET " + self.path)
        name = self.path.removeprefix("/pool/")
        file = POOL / name
        if self.path.startswith("/pool/") and "/" not in name and file.is_file():
            self.answer(200, file.read_bytes(), "application/vnd.debian.binary-package")
        else:
            self.answer(404, "", "text/plain")

    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", "0")))
        target = self.headers.get("X-Amz-Target", "")
        signed = self.headers.get("Authorization", "").startswith(
            "AWS4-HMAC-SHA256 Credential=" + KEY_ID + "/")
        token = self.headers.get("x-amz-security-token") == "fake-session-token"
        if target != "AmazonSSM.GetParameter" or not signed or not token:
            record("ssm refused %s signed=%s token=%s" % (target, signed, token))
            self.answer(400, json.dumps({"__type": "AccessDeniedException",
                                         "message": "not signed with the fake key"}))
            return
        request = json.loads(body)
        name = request["Name"]
        file = SSM / name.lstrip("/")
        record("ssm GetParameter %s decryption=%s found=%s" % (
            name, request.get("WithDecryption"), file.is_file()))
        if not file.is_file():
            self.answer(400, json.dumps({"__type": "ParameterNotFound", "message": ""}))
            return
        self.answer(200, json.dumps({"Parameter": {
            "Name": name, "Type": "SecureString", "Value": file.read_text()}}))


def serve(server):
    server.serve_forever()


def main():
    metadata = http.server.ThreadingHTTPServer(("169.254.169.254", 80), Metadata)
    service = http.server.ThreadingHTTPServer(("127.0.0.1", 443), Service)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(sys.argv[1], sys.argv[2])
    service.socket = context.wrap_socket(service.socket, server_side=True)
    threading.Thread(target=serve, args=(metadata,), daemon=True).start()
    serve(service)


if __name__ == "__main__":
    main()
