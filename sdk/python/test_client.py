"""Invoked by the Go loopback fixture in sdk/go/client_test.go."""
import re
import sys

from mianyu import APIError, Client


def main(origin):
    assert re.fullmatch(r"http://127\.0\.0\.1:\d+", origin)
    client = Client(origin, "prj_demo", "demo", "mock+secret&")
    for invalid in (lambda: client.create({}, ""), lambda: client.environment("../"),
                    lambda: Client("http://example.org", "p", "id", "secret")):
        try:
            invalid()
            raise AssertionError("invalid input accepted")
        except ValueError:
            pass
    created = client.create({"name": "demo"}, "key1")
    assert client.wait(created["operationId"])["status"] == "SUCCEEDED"
    client.change("env_1", "update", {}, "key2", 2)
    client.renew("abc", 30, "key3")
    client.sso("alex")
    for identifier, status in (("not-found", 404), ("redirect", 302)):
        try:
            client.environment(identifier)
            raise AssertionError("expected APIError")
        except APIError as exc:
            assert exc.status == status
            assert status != 404 or exc.request_id == "req-404"


if __name__ == "__main__":
    main(sys.argv[1])
