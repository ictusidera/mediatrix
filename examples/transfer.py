"""Run an isolated two-process benchmark from the repository root.
python examples/transfer.py ./mediatrixd --count 32 --mib 2 --data random
"""
import argparse
from contextlib import ExitStack
import hashlib
import os
import shutil
from pathlib import Path
import tempfile
import time

from verify import Node, stop


def wait(node, job):
    deadline = time.monotonic() + 300
    while job["status"] in ("packing", "sending"):
        if time.monotonic() >= deadline:
            raise TimeoutError("job did not finish")
        time.sleep(0.01)
        job = node.api("GET", "/transfers/" + job["transfer_id"], token=node.app)
    return job


def run(root, stack, count, size, data, samples):
    a, b = Node(root, "source"), Node(root, "inbox")
    for node in (a, b):
        node.start(stack)
    for node in (a, b):
        stop(node.proc)
    aid, bid = a.info["peer_id"], b.info["peer_id"]
    dest = "service:documents"
    source = a.root / "outbox"
    source.mkdir()
    files, expected = [], []
    if samples:
        if not samples.is_dir():
            raise ValueError("samples must be a directory")
        paths = sorted(p for p in samples.iterdir() if not p.is_symlink() and p.is_file())[:count]
        if not paths:
            raise ValueError("no regular sample files")
        count = len(paths)
    total = 0
    for i in range(count):
        filename = f"資料-{i}.bin"
        if samples:
            if paths[i].stat().st_size > 64 << 20:
                raise ValueError("sample exceeds 64 MiB")
            shutil.copyfile(paths[i], source / filename)
            block = (source / filename).read_bytes()
        else:
            block = os.urandom(size) if data == "random" else (os.urandom(4096) * (size // 4096))
            (source / filename).write_bytes(block)
        total += len(block)
        if total > 1 << 30:
            raise ValueError("comparison requires at most 1024 MiB total")
        expected.append(hashlib.sha256(block).hexdigest())
        files.append({"id": str(i), "path": filename})
    a.config.update(allowed_peers=[bid], transfer_routes={dest: {"peer": bid, "root": "outbox"}})
    a.config["applications"][0]["send_to"] = [dest]
    b.config.update(allowed_peers=[aid], inboxes={dest: [aid]}, file_providers=[aid])
    b.config["applications"][0]["receive_from"] = [dest]
    b.config["applications"][0]["acknowledge"] = True
    b.config["listen"] = [b.info["addrs"][0].split("/p2p/")[0]]
    a.config["listen"] = [a.info["addrs"][0].split("/p2p/")[0]]
    b.config["bootstrap"] = a.info["addrs"]
    b.start(stack)
    a.config["bootstrap"] = b.info["addrs"]
    a.start(stack)
    print(f"{count} files, {total} bytes, {len(set(expected))} unique, "
          f"{'samples' if samples else data}, same-host TCP")
    begin = time.perf_counter()
    keys = []
    for f in files:
        key = a.api("POST", "/files", (source / f["path"]).read_bytes(), expected=201)["key"]
        a.api("PUT", "/files/access", {"key": key, "allowed_peers": [bid]}, expected=204)
        keys.append(key)
    prepared = time.perf_counter()
    for key in keys:
        b.api("POST", "/fetch", {"key": key}, b.app)
    end = time.perf_counter()
    print(f"individual  total={end-begin:.3f}s  fetch_only={end-prepared:.3f}s")
    for key, digest in zip(keys, expected):
        assert hashlib.sha256(b.api("GET", "/files/" + digest, token=b.app)).hexdigest() == digest

    for fmt in ["tar", "tar.zst"]:
        req = {"destination": dest, "request_id": fmt, "format": fmt, "files": files}
        start = time.perf_counter()
        job = wait(a, a.api("POST", "/transfers", req, a.app, 202))
        elapsed = time.perf_counter() - start
        assert job["status"] == "completed", (job["status"], job.get("error"))
        print(f"{fmt:11} total={elapsed:.3f}s  archive={job['archive_bytes']} bytes")
        path = "/transfers/" + job["transfer_id"]
        assert b.api("GET", path, token=b.app)["files"] == job["files"]
        assert len(job["files"]) == count and job["bytes"] == total
        for i, (entry, digest) in enumerate(zip(job["files"], expected)):
            assert entry["sha256"] == digest and entry["id"] == str(i)
            body = b.api("GET", f"{path}/files/{i}", token=b.app)
            assert hashlib.sha256(body).hexdigest() == digest
        assert a.api("POST", "/transfers", req, a.app, 202)["status"] == "completed"
        a.api("POST", "/transfers", dict(req, files=files + [{"id": "extra", "path": files[0]["path"]}]),
              a.app, 409)
        b.api("POST", "/transfers", req, b.app, 403)
        a.api("GET", path + "/files/0", token=a.app, expected=404)
    a.api("POST", "/transfers", dict(req, files=[{"id": "bad", "path": "../node.json"}]), a.app, 400)
    stop(a.proc)
    stop(b.proc)
    b.start(stack)
    a.config["bootstrap"] = b.info["addrs"]
    a.start(stack)
    assert len(b.api("GET", "/transfers", token=b.app)) == 2
    assert a.api("GET", path, token=a.app)["status"] == "completed"
    assert hashlib.sha256(b.api("GET", path + "/files/0", token=b.app)).hexdigest() == expected[0]
    for transfer_id in b.api("GET", "/transfers", token=b.app):
        inbox = "/transfers/" + transfer_id
        for _ in range(2):
            assert b.api("POST", inbox + "/ack", token=b.app)["status"] == "acknowledged"
        b.api("GET", inbox + "/files/0", token=b.app, expected=404)
    assert b.api("GET", "/node")["inbox_bytes"] == 0
    print("PASS  transfer, receipts, byte equality, access control and restart")


if __name__ == "__main__":
    if not __debug__:
        raise RuntimeError("run without -O")
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("daemon")
    parser.add_argument("--count", type=int, default=8)
    parser.add_argument("--mib", type=int, default=1)
    parser.add_argument("--data", choices=["random", "repeated"], default="random")
    parser.add_argument("--samples", type=Path, help="copy up to --count regular files from this folder")
    args = parser.parse_args()
    if not (1 <= args.count <= 4095 and 1 <= args.mib <= 64 and (args.samples or args.count * args.mib <= 1024)):
        parser.error("comparison requires 1..64 MiB/file and up to 1024 MiB total")
    with tempfile.TemporaryDirectory() as tmp, ExitStack() as resources:
        run(Path(tmp), resources, args.count, args.mib << 20, args.data, args.samples)
