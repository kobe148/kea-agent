"""Can a peer finish while another tenant's planning calls remain blocked?"""

import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import secrets
import subprocess
import tempfile
import threading
import time

from restart import BIN, check, request, server


WINDOW = "2026-06-01T12:00:00Z"
JOB = {"skill": "incident", "ref": "checkout", "thread": "shared", "window": WINDOW}


def write_private(path, value):
    path.write_text(json.dumps(value))
    path.chmod(0o600)


def provision(directory, port):
    subprocess.run([BIN, "init", "-dir", directory], check=True, stdout=subprocess.DEVNULL)
    hot = (directory / "owner.token").read_text().strip()
    peer = secrets.token_urlsafe(32)
    access = directory / "access.local.json"
    accounts = json.loads(access.read_text())
    # Same actor, skill, ref, thread, window and idempotency key. Only the
    # authenticated tenant distinguishes these two requests.
    accounts.append({
        "owner": {"tenant": "peer", "actor": "operator"},
        "token_sha256": hashlib.sha256(peer.encode()).hexdigest(),
        "read": [{"skill": "incident", "ref": "checkout"}],
    })
    write_private(access, accounts)
    write_private(directory / "limits.local.json", {
        "pending": 8, "tenant_pending": 4, "active": 4, "tenant_active": 2,
    })
    write_private(directory / "runtime.local.json", {
        "models": [{"model": "test", "url": f"http://127.0.0.1:{port}/plan",
                    "parallel": 4, "per_second": 1000, "timeout_ms": 4000}],
        "incidents": [
            {"tenant": "demo", "ref": "checkout", "window": WINDOW, "requests": 1200,
             "errors": 120, "p95_ms": 970, "symptom": "timeout", "change": "deployment"},
            {"tenant": "peer", "ref": "checkout", "window": WINDOW, "requests": 1300,
             "errors": 2, "p95_ms": 95, "symptom": "none", "change": "none"},
        ],
    })
    return hot, peer


def exercise(url, hot, peer, both_waiting, release):
    runs = url + "/v1/runs"

    def submit(token, number, expected=201):
        return request(runs, token, JOB, expected, **{"Idempotency-Key": f"case-{number}"})

    def completed(token, task_id, tenant, reason, expected_errors, units):
        path = runs + "/" + task_id
        request(path + "/events", token)
        run = request(path, token)
        check(run["next"]["reason"] == reason, "incorrect diagnosis")
        check(run["reserved_units"] == units, "incorrect tenant accounting")
        facts = {s["fact"]["tool"]: s["fact"] for s in run["task"]["steps"]}
        check(all(f["tenant"] == tenant for f in facts.values()), "mixed tenants")
        check(facts["traffic"]["values"]["errors"] == expected_errors, "mixed receipts")
        return run

    ids = [submit(hot, n)["task"]["id"] for n in range(4)]
    check(both_waiting.wait(3), "two planner requests did not arrive")
    submit(hot, 4, 429)
    check(submit(hot, 0, 200)["task"]["id"] == ids[0], "retry rejected by admission cap")

    # A successful, differently scoped decision must commit while the first
    # two calls are still blocked. Timing alone would not prove isolation.
    started = time.monotonic()
    peer_id = submit(peer, 0)["task"]["id"]
    check(peer_id not in ids, "idempotency collision across tenants")
    completed(peer, peer_id, "peer", "below_threshold", "2", 10)
    elapsed = (time.monotonic() - started) * 1000
    for suffix in ("", "/events", "/replay"):
        request(runs + "/" + ids[0] + suffix, peer, expected=404)
        request(runs + "/" + peer_id + suffix, hot, expected=404)
    active = [request(runs + "/" + task_id, hot) for task_id in ids]
    check(sum(r["attempts"] for r in active) == 2 and all(
        not r["task"]["steps"] and r["next"]["status"] == "ready" for r in active
    ), "tenant active cap or in-flight isolation failed")
    release.set()
    for task_id in ids:
        run = completed(hot, task_id, "demo", "propose_ticket", "120", 20)
        check(run["next"]["status"] == "approval" and "action" not in run, "unexpected write")
    for token, sample, units in ((hot, 4, 80), (peer, 1, 10)):
        metrics = request(url + "/v1/metrics", token)
        check(metrics["sample"] == sample and metrics["reserved_units"] == units,
              "tenant metrics crossed scopes")
    return elapsed


def main():
    both_waiting, release = threading.Event(), threading.Event()
    lock = threading.Lock()
    calls = 0

    class Planner(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_POST(self):
            nonlocal calls
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            prompt = json.loads(body["messages"][-1]["content"])
            with lock:
                calls += 1
                hold = calls <= 2
                if calls == 2:
                    both_waiting.set()
            if hold and not release.wait(6):
                return
            reply = json.dumps({"choices": [{"finish_reason": "stop", "message": {
                "content": json.dumps({"tool": prompt["allowed"][0]})
            }}]}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(reply)))
            self.end_headers()
            self.wfile.write(reply)

    with ThreadingHTTPServer(("127.0.0.1", 0), Planner) as planner, \
            tempfile.TemporaryDirectory(prefix="kea-tenants-") as tmp:
        directory = Path(tmp, "state")
        hot, peer = provision(directory, planner.server_port)
        thread = threading.Thread(target=planner.serve_forever, daemon=True)
        thread.start()
        try:
            with server(directory, 4) as (_, url):
                try:
                    elapsed = exercise(url, hot, peer, both_waiting, release)
                    check(calls == 9, "missing or duplicate model request")
                    print(f"PASS: peer finished in {elapsed:.1f} ms with 2 stalled calls, "
                          "4 pending, isolated receipts, budgets and access")
                finally:
                    release.set()
        finally:
            planner.shutdown()
            thread.join()


if __name__ == "__main__":
    main()
