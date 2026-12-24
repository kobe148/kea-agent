"""Black-box recovery test. Requires a compiled Kea and Python 3.10+."""

import contextlib
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from urllib.parse import urlsplit

BIN = str(Path(sys.argv[1] if len(sys.argv) > 1 else "bin/kea").resolve())

# Fixture credentials are only for the original ephemeral service. Refuse
# every redirect, including a second loopback port, and ignore global proxies.
class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())


def check(condition, message):
    if not condition:
        raise RuntimeError(message)


@contextlib.contextmanager
def server(directory, workers):
    proc = subprocess.Popen(
        [BIN, "serve", "-dir", directory, "-addr", "127.0.0.1:0",
         "-workers", str(workers)],
        stdout=subprocess.PIPE, text=True,
    )
    try:
        line = proc.stdout.readline()
        match = re.search(r"http://127\.0\.0\.1:[0-9]+", line)
        check(match, "service failed to start")
        yield proc, match.group()
    finally:
        if proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(timeout=8)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
                raise
        proc.stdout.close()


def request(url, token, data=None, expected=200, **headers):
    dest = urlsplit(url)
    check(dest.scheme == "http" and dest.hostname == "127.0.0.1" and dest.port
          and dest.username is None and not dest.fragment, "expected the local test service")
    headers["Content-Type"] = "application/json"
    headers.setdefault("Idempotency-Key", "recovery-check")
    req = urllib.request.Request(
        url, None if data is None else json.dumps(data).encode(), headers
    )
    req.add_unredirected_header("Authorization", "Bearer " + token)
    try:
        res = HTTP.open(req, timeout=15)
    except urllib.error.HTTPError as err:
        res = err
    with res:
        check(res.status == expected, f"HTTP {res.status}, expected {expected}")
        if res.headers.get_content_type() == "text/event-stream":
            return [json.loads(x[6:]) for x in res if x.startswith(b"data: ")]
        return json.load(res)


def main():
    with tempfile.TemporaryDirectory(prefix="kea-restart-") as tmp:
        directory = Path(tmp, "state")
        subprocess.run([BIN, "init", "-dir", directory], check=True)
        token = (directory / "owner.token").read_text().strip()
        payload = {"skill": "reconcile", "ref": "order-42"}
        with server(directory, 0) as (proc, url):
            run = request(url + "/v1/runs", token, payload, 201)
            path = "/v1/runs/" + run["task"]["id"]
            check(run["next"]["status"] == "waiting", "missed clarification")
            request(url + path + "/input", token, {
                "version": 1, "window": "2026-06-01", "reported": 400,
            })
            subprocess.run([BIN, "step", "-dir", directory], check=True)
            first = request(url + path, token)
            check(len(first["task"]["steps"]) == 1, "bad first checkpoint")
            # Deliberately bypass graceful shutdown, preserving only the DB/WAL.
            proc.kill()
            proc.wait(timeout=5)

        with server(directory, 2) as (proc, url):
            events = request(url + path + "/events", token)
            retry = request(url + "/v1/runs", token, payload)
            check(retry["task"]["id"] == run["task"]["id"], "duplicate run")
            check(retry["next"]["reason"] == "page_api_gap", "bad diagnosis")
            check(retry["attempts"] == 3 and retry["version"] == 5, "re-read")
            check(retry["task"]["steps"][0] == first["task"]["steps"][0],
                  "overwrote the first receipt")
            check([e["seq"] for e in events] == list(range(1, len(events)+1)),
                  "event gap")
            tail = request(url + path + "/events", token,
                           **{"Last-Event-ID": str(events[-2]["seq"])})
            check(tail == events[-1:], "SSE repeated or skipped an event")
            # Reload a complete replacement rather than writing the active
            # file in place. The process should revoke the existing token.
            new = directory / "new"
            new.write_text("[]")
            new.chmod(0o600)
            os.replace(new, directory / "access.local.json")
            proc.send_signal(signal.SIGHUP)
            until = time.monotonic() + 3
            while True:
                try:
                    request(url + path, token, expected=401)
                    break
                except RuntimeError:
                    if time.monotonic() >= until:
                        raise
                    time.sleep(0.05)
            print(f"PASS: kill/reopen, 3 reads, {len(events)} ordered events, "
                  "SSE resume, idempotency and live revocation")


if __name__ == "__main__":
    main()
