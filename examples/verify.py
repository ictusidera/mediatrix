"""Run a two-daemon integration test on Windows or Linux. Python 3.10+."""
import hashlib
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile
import time
from contextlib import ExitStack
from http.client import HTTPConnection

DAEMON = Path(sys.argv[1]).resolve()
HANDLER = Path(__file__).with_name("python-handler.py")


def stop(proc):
    if proc.poll() is None:
        proc.kill()  # abrupt exit exercises lock release and restart
    proc.wait(timeout=10)


class Node:
    def __init__(self, root, name):
        self.root = root / name
        self.root.mkdir()
        self.initialized = False
        self.admin = secrets.token_urlsafe()
        self.app = secrets.token_urlsafe()
        token = self.root / "app.token"
        with open(token, "x", encoding="ascii", opener=lambda p, f: os.open(p, f, 0o600)) as f:
            f.write(self.app)
        self.config = {
            "data_dir": "data", "api_addr": "127.0.0.1:0", "network": "verify",
            "listen": ["/ip4/127.0.0.1/tcp/0"], "discovery": "static",
            "applications": [{"name": "test", "token_file": "app.token",
                              "services": ["service:demo"], "read_files": True}]
        }

    def start(self, stack):
        cfg = self.root / "node.json"
        cfg.write_text(json.dumps(self.config), encoding="utf-8")
        if not self.initialized:
            subprocess.run([DAEMON, "--config", cfg, "--init"], check=True, timeout=20)
            self.initialized = True
        log = self.root / f"{secrets.token_hex(6)}.log"
        self.proc = subprocess.Popen(
            [DAEMON, "--config", cfg, "--log-file", log],
            env=dict(os.environ, MEDIATRIX_API_TOKEN=self.admin))
        stack.callback(stop, self.proc)
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline and self.proc.poll() is None:
            if log.exists():
                for line in log.read_bytes().splitlines(keepends=True):
                    if not line.endswith(b"\n"):
                        continue
                    event = json.loads(line)
                    if event["msg"] == "daemon started":
                        self.addr = event["api_addr"]
                        self.info = self.api("GET", "/node")
                        return
            time.sleep(0.05)
        raise RuntimeError("daemon did not start")

    def api(self, method, path, body=None, token=None, expected=200):
        binary = isinstance(body, bytes)
        headers = {"Authorization": "Bearer " + (token or self.admin),
                   "Content-Type": "application/octet-stream" if binary else "application/json"}
        if body is not None and not binary:
            body = json.dumps(body).encode()
        conn = HTTPConnection(self.addr, timeout=15)
        try:
            conn.request(method, "/v1" + path, body, headers)
            response = conn.getresponse()
            data = response.read()
            if response.status != expected:
                raise RuntimeError(f"{path}: expected {expected}, received {response.status}")
            if response.getheader("Content-Type") == "application/octet-stream":
                return data
            return json.loads(data) if data else None
        finally:
            conn.close()


def verify(root, stack):
    a, b = Node(root, "provider"), Node(root, "caller")
    for node in (a, b):
        node.start(stack)
        stop(node.proc)
    aid, bid = a.info["peer_id"], b.info["peer_id"]
    a.config["allowed_peers"] = [bid]
    b.config["allowed_peers"] = [aid]
    b.config["service_providers"] = {"service:demo": [aid]}
    b.config["file_providers"] = [aid]
    a.start(stack)
    b.config["bootstrap"] = a.info["addrs"]
    b.start(stack)
    handler = subprocess.Popen([sys.executable, HANDLER, "--database", root / "operations.db"], stdout=subprocess.PIPE, text=True)
    stack.callback(stop, handler)
    url = handler.stdout.readline().strip()
    a.api("PUT", "/services", {"name": "service:demo", "url": url,
                               "allowed_peers": [bid]}, expected=204)
    b.api("GET", "/node", token=b.app, expected=403)
    b.api("GET", "/health", token="invalid", expected=401)
    rpc = {"service": "service:demo", "method": "add", "params": [20, 22],
           "request_id": "test-1"}
    assert b.api("POST", "/call", rpc, b.app)["result"] == 42
    update = dict(rpc, method="increment", params={"operation": "order-1", "amount": 4},
                  request_id="update-1")
    assert b.api("POST", "/call", update, b.app)["result"] == 4
    payload = os.urandom(128 * 1024)
    key = "file:sha256:" + hashlib.sha256(payload).hexdigest()
    assert a.api("POST", "/files", payload, expected=201)["key"] == key
    b.api("POST", "/fetch", {"key": key}, b.app, expected=404)
    a.api("PUT", "/files/access", {"key": key, "allowed_peers": [bid]}, expected=204)
    stop(b.proc)
    stop(a.proc)
    for node in (a, b):
        subprocess.run([DAEMON, "--config", node.root / "node.json", "--check"], check=True, timeout=20)
    a.start(stack)
    b.config["bootstrap"] = a.info["addrs"]
    b.start(stack)
    assert a.info["peer_id"] == aid and b.info["peer_id"] == bid
    assert b.api("POST", "/call", rpc, b.app, 409)["error"]["outcome_unknown"]
    lookup = dict(rpc, method="lookup", params={"operation": "order-1"}, request_id="lookup-1")
    assert b.api("POST", "/call", lookup, b.app)["result"] == 4
    # Simulate a second dispatch with the same business ID.
    assert b.api("POST", "/call", dict(update, request_id="repeat"), b.app)["result"] == 4
    update["params"]["amount"] = 5
    conflict = b.api("POST", "/call", dict(update, request_id="changed"), b.app)
    assert conflict["error"]["code"] == "operation_conflict"
    changed = dict(rpc, params=[42])
    assert b.api("POST", "/call", changed, b.app, 409)["error"]["code"] == "request_mismatch"
    assert b.api("POST", "/call", changed, b.admin, 409)["error"]["code"] == "conflict"
    rpc["request_id"] = "test-2"
    assert b.api("POST", "/call", rpc, b.app)["result"] == 42
    b.api("POST", "/fetch", {"key": key}, b.app)
    assert b.api("GET", "/files/" + key.split(":")[-1], token=b.app) == payload
    usage = b.api("GET", "/node")
    assert usage["cache_bytes"] == usage["store_bytes"] == len(payload)
    assert usage["reservations"] >= 2 and usage["discovery"] == "static"
    stop(a.proc)
    assert b.api("POST", "/call", rpc, b.app, 409)["error"]["outcome_unknown"]
    stop(b.proc)
    for node in (a, b):
        subprocess.run([DAEMON, "--config", node.root / "node.json", "--prune-cache"], check=True, timeout=20)
    data = b.root / "data"
    assert not (data / "blobs" / key.split(":")[-1]).exists()
    assert (a.root / "data" / "blobs" / key.split(":")[-1]).read_bytes() == payload
    journal = data / "requests.db"
    journal.rename(data / "saved.db")
    failed = subprocess.run([DAEMON, "--config", b.root / "node.json"], timeout=10,
                            env=dict(os.environ, MEDIATRIX_API_TOKEN=b.admin), capture_output=True)
    assert failed.returncode != 0 and b"incomplete store" in failed.stderr and not journal.exists()
    print("PASS  RPC, verified transfer, authorization, recovery, offline conflict and durable lookup")


if __name__ == "__main__":
    if not __debug__:
        raise RuntimeError("verification requires Python assertions")
    with tempfile.TemporaryDirectory() as tmp, ExitStack() as resources:
        verify(Path(tmp), resources)
