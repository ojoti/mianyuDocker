#!/usr/bin/env python3
"""Run isolated end-to-end tests on a disposable Linux Docker host."""

import argparse
import base64
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import signal
import subprocess
import sys
import time


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


class Console:
    def __init__(self, address, password):
        require(re.fullmatch(r"127\.0\.0\.1:\d+", address), "Expected one loopback port")
        self.address = address
        self.cookie = ""
        self.call("/login", "POST", {"username": "admin", "password": password}, 204)
        require(self.cookie.startswith("mianyu_console="), "Console did not issue a session")

    def call(self, path, method="GET", body=None, status=200, etag=None):
        headers = {
            "Content-Type": "application/json", "X-Mianyu-Console": "1",
            "Origin": "http://" + self.address, "Cookie": self.cookie,
        }
        if method != "GET":
            headers["Idempotency-Key"] = secrets.token_hex(16)
        if etag:
            headers["If-Match"] = etag
        prefix = "/console" if path == "/login" else "/console/api/v1"
        conn = http.client.HTTPConnection(self.address, timeout=20)
        try:
            conn.request(method, prefix + path, None if body is None else json.dumps(body), headers)
            response = conn.getresponse()
            if path == "/login":
                self.cookie = response.getheader("Set-Cookie", "").split(";", 1)[0]
            raw = response.read()
            data = json.loads(raw) if raw else {}
            code = data.get("error", {}).get("code", "")
            require(response.status == status, f"{method} {path}: HTTP {response.status} {code}")
            return data
        finally:
            conn.close()

    def wait(self, path):
        deadline = time.monotonic() + 540
        while time.monotonic() < deadline:
            result = self.call(path)
            if result["status"] == "SUCCEEDED":
                return result.get("result", {})
            code = result.get("errorCode") or result.get("error", {}).get("code", "")
            require(result["status"] in ("QUEUED", "RUNNING"), f"{path}: {result['status']} {code}")
            time.sleep(1)
        raise TimeoutError(path)

    def change(self, path, body=None, method="POST", etag=None):
        result = self.call(path, method, body, 202, etag)
        self.wait("/operations/" + result["operationId"])
        return result["environmentId"]

    def tool(self, env, kind, **params):
        body = {"environmentId": env, "kind": kind, **params}
        result = self.call("/admin/tools", "POST", body, 202)
        return self.wait("/admin/tools/" + result["id"])

    def check_environment(self, env, node, phase):
        data = self.call("/environments/" + env)
        status = data["status"]
        require(status["nodeId"] == node and status["phase"] == phase, f"{env}: expected {node} {phase}")
        return '"revision-%d"' % data["revision"]


def exercise(api, s3):
    deadline = time.monotonic() + 90
    while True:
        nodes = api.call("/admin/nodes")["items"]
        if {n["id"] for n in nodes if n["status"] == "READY" and n["dockerVersion"]} == {"test-a", "test-b"}:
            break
        require(time.monotonic() < deadline, "Two real Docker nodes did not register")
        time.sleep(1)
    template = api.call("/admin/templates/tpl_node")["items"][0]
    require(template["volumePath"] == "/home/node", "Expected persistent Node template")
    api.call("/admin/templates/tpl_node", "PUT", {**template, "status": "ACTIVE"})
    print("Two engines registered. Creating a persistent workspace.", flush=True)
    resources = {"cpuMilli": 500, "memoryMiB": 512}
    source = api.change("/projects/prj_demo/environments", {
        "templateId": "tpl_node", "name": "source", "nodeId": "test-a",
        "resources": {"requests": resources, "limits": {**resources, "pids": 256}},
        "lifecycle": {"ttlSeconds": 3600, "stopGracePeriodSeconds": 2},
    })
    api.check_environment(source, "test-a", "RUNNING")
    action = f"/environments/{source}/actions/"
    filename = "acceptance.bin"
    original, changed = (base64.b64encode(secrets.token_bytes(4096)).decode() for _ in range(2))

    def verify_file(env, expected):
        result = api.tool(env, "READ", path=filename)
        require(result["data"] == expected, f"{env}: file did not match expected content")

    def archive(remote=False):
        saved = api.tool(source, "BACKUP", remote=remote)
        archive_id = saved["backupId"]
        require(re.fullmatch(r"bak_[0-9a-f]{32}", archive_id), "Invalid archive identifier")
        print(f"Created {'S3' if remote else 'local'} backup: mianyu/{source}/{archive_id}.tar", flush=True)
        return archive_id

    def check_archive(archive_id, remote=False):
        checked = api.tool(source, "VERIFY_BACKUP", backupId=archive_id)
        records = api.call(f"/admin/environments/{source}/backups")["items"]
        record = next(b for b in records if b["id"] == archive_id)
        require(record["currentCold"] and record["verifiedAt"] and record["remote"] == remote
                and record["nodeId"] == "test-a",
                "Unexpected backup origin")
        require(record["size"] == checked["size"] > 4096 and record["digest"] == checked["digest"],
                "Backup verification mismatch")

    api.tool(source, "WRITE", path=filename, data=original)
    api.change(action + "stop")
    api.check_environment(source, "test-a", "STOPPED")
    local = archive()
    check_archive(local)
    api.change(action + "start")
    api.tool(source, "WRITE", path=filename, data=changed)
    verify_file(source, changed)
    api.change(action + "stop")
    api.tool(source, "RESTORE", backupId=local)
    api.change(action + "start")
    verify_file(source, original)
    print("Cold backup, verification and in-place restore passed.", flush=True)

    etag = api.check_environment(source, "test-a", "RUNNING")
    denied = api.call(action + "clone", "POST", {
        "name": "wrong-node", "nodeId": "test-b", "backupId": local,
    }, 409, etag)
    require(denied["error"]["code"] == "STATE_CONFLICT", "Local archives must stay on their node")
    copy = api.change(action + "clone", {"name": "copy", "nodeId": "test-a", "backupId": local}, etag=etag)
    require(copy != source, "Clone reused the source environment")
    api.check_environment(copy, "test-a", "RUNNING")
    verify_file(copy, original)
    api.tool(copy, "WRITE", path=filename, data=changed)
    verify_file(copy, changed)
    verify_file(source, original)
    empty = api.change(action + "clone", {"name": "empty", "nodeId": "test-b"}, etag=etag)
    api.check_environment(empty, "test-b", "RUNNING")
    files = api.tool(empty, "FILES").get("files", [])
    require(not any(f["name"] == filename for f in files), "Configuration-only clone copied data")
    api.tool(empty, "WRITE", path=filename, data=changed)
    verify_file(empty, changed)
    api.tool(source, "DROP_BACKUP", backupId=local)
    print("Independent data clone and cross-node configuration clone passed.", flush=True)

    targets = [copy, empty]
    if s3:
        api.change(action + "stop")
        etag = api.check_environment(source, "test-a", "STOPPED")
        remote = archive(True)
        try:
            check_archive(remote, True)
            target = api.change(action + "clone", {
                "name": "moved", "nodeId": "test-b", "backupId": remote, "migrate": True,
            }, etag=etag)
            api.check_environment(source, "test-a", "STOPPED")
            api.check_environment(target, "test-b", "RUNNING")
            verify_file(target, original)
            targets.append(target)
        finally:
            api.tool(source, "DROP_BACKUP", backupId=remote)
        print("Cross-node migration with S3 data passed.", flush=True)
    else:
        print("SKIP: S3 cross-node migration requires --verify-s3.", flush=True)
    for env in targets + [source]:
        api.change("/environments/" + env, method="DELETE")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--disposable-linux-host", action="store_true", required=True,
                        help="Allow two privileged Docker-in-Docker engines on a disposable test host.")
    parser.add_argument("--verify-s3", action="store_true", help="Use dedicated MIANYU_TEST_S3_* settings.")
    args = parser.parse_args()
    socket = Path("/var/run/docker.sock")
    require(sys.platform.startswith("linux") and socket.is_socket(), "A local Linux Docker host is required")
    project = "mianyu-test-" + secrets.token_hex(12)
    config = Path(__file__).resolve().with_name("multinode-test.compose.yml")
    # Do not read the installed project's .env, Compose file(s), Docker context or S3 credentials.
    env = {key: os.environ[key] for key in ("HOME", "PATH", "LANG", "TERM") if key in os.environ}
    for key in ("PG", "JWT", "API", "ADMIN", "TOKEN_A", "TOKEN_B"):
        env["TEST_" + key] = secrets.token_hex(32)
    if args.verify_s3:
        for key in ("BUCKET", "REGION", "ACCESS_KEY", "SECRET_KEY", "ENDPOINT"):
            name = "TEST_S3_" + key
            value = os.getenv("MIANYU_" + name, "")
            require(value or key == "ENDPOINT", "Missing MIANYU_" + name)
            env[name] = value
        require(env["TEST_S3_BUCKET"].startswith("mianyu-test-"), "Use a dedicated mianyu-test-* bucket")
        endpoint = env["TEST_S3_ENDPOINT"]
        require(not endpoint or endpoint.startswith("https://"), "Only HTTPS S3 endpoints are allowed")

    def compose(*args, capture=False):
        command = ["docker", "--host", "unix://" + str(socket), "compose",
                   "--env-file", "/dev/null", "-p", project, "-f", str(config), *args]
        result = subprocess.run(command, check=True, env=env, text=True,
                                stdout=subprocess.PIPE if capture else None)
        return result.stdout.strip() if capture else None

    def terminate(*_):
        raise SystemExit(143)

    signal.signal(signal.SIGTERM, terminate)
    print("Temporary Compose project:", project, flush=True)
    compose("config", "--quiet")
    try:
        compose("up", "--build", "-d", "--wait", "--wait-timeout", "180", "agent-a", "engine-b")
        address = compose("port", "control-plane", "8080", capture=True)
        api = Console(address, env["TEST_ADMIN"])
        created = api.call("/admin/nodes", "POST", {"id": "test-b"})
        env["TEST_TOKEN_B"] = created["token"]
        compose("up", "--build", "-d", "--no-deps", "agent-b")
        exercise(api, args.verify_s3)
        for engine in ("engine-a", "engine-b"):
            for kind in ("container", "volume", "network"):
                flags = ["-aq"] if kind == "container" else ["-q"]
                remaining = compose("exec", "-T", engine, "docker", kind, "ls", *flags,
                                    "--filter", "label=com.mianyu.managed=true", capture=True)
                require(not remaining, f"{engine}: leaked managed {kind}")
    finally:
        compose("down", "--volumes", "--rmi", "local")
    print("PASS: multi-node deployment, backup, restore, clone and cleanup")


if __name__ == "__main__":
    main()
