"""Small synchronous Python 3 client for the mianyuDocker v1 API."""
import json
import re
import time
from urllib.error import HTTPError
from urllib.parse import urlencode, urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener


class APIError(Exception):
    def __init__(self, status, data):
        error = data.get("error", {})
        self.status = status
        self.code = error.get("code", "")
        self.retryable = bool(error.get("retryable"))
        self.request_id = data.get("requestId", "")
        super().__init__(f"HTTP {status} {self.code} (request {self.request_id})")


class _NoRedirects(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def _id(value):
    if not isinstance(value, str) or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}", value):
        raise ValueError("invalid resource ID")
    return value


class Client:
    def __init__(self, origin, project, client_id, secret):
        url = urlsplit(origin)
        local = url.hostname in ("localhost", "127.0.0.1", "::1")
        if (not url.hostname or url.username is not None or url.path not in ("", "/")
                or any(ch in origin for ch in ("?", "#", "\\", "\r", "\n", "\t"))
                or not (url.scheme == "https" or (local and url.scheme == "http"))
                or not client_id or not secret):
            raise ValueError("expected HTTPS origin (HTTP only on loopback) and credentials")
        self._origin = origin.rstrip("/")
        self._project = "/projects/" + _id(project)
        self._auth = urlencode({"grant_type": "client_credentials", "client_id": client_id,
                                "client_secret": secret}).encode()
        self._http = build_opener(_NoRedirects())
        self._refresh = 0

    def _send(self, request):
        try:
            with self._http.open(request, timeout=20) as response:
                if response.status == 204:
                    return {}
                return json.loads(response.read(8 << 20))
        except HTTPError as exc:
            with exc:
                try:
                    body = json.loads(exc.read(65536))
                except ValueError:
                    body = {}
            if exc.code == 401:
                self._refresh = 0
            raise APIError(exc.code, body if isinstance(body, dict) else {}) from None

    def _call(self, method, path, payload=None, key="", revision=0):
        if method != "GET" and not path.endswith("/sso") and not re.fullmatch(r"[!-~]{1,128}", key):
            raise ValueError("invalid or missing idempotency key")
        now = time.monotonic()
        if now >= self._refresh:
            auth = self._send(Request(self._origin + "/oauth2/token", data=self._auth,
                                      headers={"Content-Type": "application/x-www-form-urlencoded"}))
            self._token = auth["access_token"]
            self._refresh = now + int(auth["expires_in"]) - 30
        headers = {"Authorization": "Bearer " + self._token, "Content-Type": "application/json"}
        if key:
            headers["Idempotency-Key"] = key
        if revision:
            headers["If-Match"] = f'"revision-{revision}"'
        data = None if payload is None else json.dumps(payload, allow_nan=False).encode()
        return self._send(Request(self._origin + "/api/v1" + path, method=method,
                                  headers=headers, data=data))

    def create(self, payload, key):
        return self._call("POST", self._project + "/environments", payload, key)

    def environment(self, identifier):
        return self._call("GET", "/environments/" + _id(identifier))

    def change(self, identifier, action, payload, key, revision=0):
        path = "/environments/" + _id(identifier)
        if action == "delete":
            return self._call("DELETE", path, None, key)
        if action in ("start", "stop", "restart"):
            return self._call("POST", path + "/actions/" + action, payload, key)
        if action not in ("update", "ports", "reinstall") or type(revision) is not int or revision < 1:
            raise ValueError("unknown action or missing positive revision")
        if action == "update":
            return self._call("PATCH", path, payload, key, revision)
        return self._call("POST", path + "/actions/" + action, payload, key, revision)

    def operation(self, identifier):
        return self._call("GET", "/operations/" + _id(identifier))

    def wait(self, identifier, timeout=600):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            op = self.operation(identifier)
            if op["status"] in ("SUCCEEDED", "FAILED", "CANCELED"):
                return op
            if op["status"] not in ("QUEUED", "RUNNING"):
                raise ValueError("unknown operation status")
            time.sleep(min(2, max(0, deadline - time.monotonic())))
        raise TimeoutError("polling timed out; query the original operation again")

    def provision(self, payload, key):
        return self._call("POST", self._project + "/orders", payload, key)

    def order(self, identifier):
        return self._call("GET", self._project + "/orders/" + _id(identifier))

    def renew(self, identifier, days, key):
        if type(days) is not int or not 1 <= days <= 3650:
            raise ValueError("invalid renewal days")
        return self._call("POST", self._project + "/orders/" + _id(identifier) + "/renew",
                          {"days": days}, key)

    def adjust(self, identifier, change, key):
        return self._call("POST", self._project + "/orders/" + _id(identifier) + "/adjust",
                          change, key)

    def sso(self, user):
        return self._call("POST", self._project + "/sso", {"userId": _id(user)})
