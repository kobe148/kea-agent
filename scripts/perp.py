"""Black-box perpetual investigations. Synthetic files and loopback only."""

import json
from pathlib import Path
import subprocess
import tempfile

from restart import BIN, check, request, server

WINDOW = "2026-06-01T12:00:00Z"
PAYLOAD = {"skill": "perp_reconcile", "ref": "case-42", "window": WINDOW}


def submit(url, token, key, status=201, payload=PAYLOAD):
    return request(url + "/v1/runs", token, payload, status, **{"Idempotency-Key": key})


def finish(url, token, path, reason, steps):
    events = request(url + path + "/events", token)
    check(events and [e["seq"] for e in events] == list(range(1, len(events) + 1)),
          "event sequence")
    run = request(url + path, token)
    trace = request(url + path + "/replay", token)
    check(run["task"]["data_mode"] == "export" and "action" not in run, "scope or effect")
    check(len(run["task"]["steps"]) == steps and run["next"]["reason"] == reason, "wrong stop")
    check(trace["usage"]["model_attempts"] == 0 and trace["decision"] == run["next"],
          "planner invoked or replay changed")
    return run


def save(path, data):
    path.write_text(json.dumps(data))
    path.chmod(0o600)


def main():
    with tempfile.TemporaryDirectory(prefix="kea-perp-") as tmp:
        directory = Path(tmp, "service")
        subprocess.run([BIN, "init", "-dir", directory], check=True)
        token = (directory / "owner.token").read_text().strip()
        other = (directory / "reviewer.token").read_text().strip()
        folder = directory / "artifacts"
        folder.mkdir(mode=0o700)
        source = folder / "case.json"
        packet = json.loads(subprocess.check_output([BIN, "perp", "-template"]))
        save(source, packet)
        save(directory / "runtime.local.json", {
            "perp": [{"tenant": "demo", "ref": "case-42", "name": "case.json"}],
            # An unreachable planner must never be needed for these checks.
            "models": [{"url": "http://127.0.0.1:1/chat", "model": "unused",
                        "timeout_ms": 100, "parallel": 1, "per_second": 1}],
        })
        local = json.loads(subprocess.check_output(
            [BIN, "perp", "-file", source, "-skill", PAYLOAD["skill"], "-json"]))
        with server(directory, 2) as (_, url):
            submit(url, other, "denied", 403)
            submit(url, token, "other-resource", 403, {**PAYLOAD, "ref": "settled"})
            run = submit(url, token, "first")
            path = "/v1/runs/" + run["task"]["id"]
            request(url + path, other, expected=404)
            request(url + path + "/replay", other, expected=404)
            old = finish(url, token, path, "missing_entry", 3)
            check(old["next"]["status"] == "review", "allowed an incomplete ledger")
            actual = [s["fact"] for s in old["task"]["steps"]]
            check(actual == local["results"][0]["evidence"], "CLI and server disagree")
            check(submit(url, token, "first", 200)["task"]["id"] == run["task"]["id"], "retry")

        # Persist one step, kill the worker host and switch to a separately
        # prepared revision. Existing receipts must never mix with the new one.
        with server(directory, 0) as (proc, url):
            partial = submit(url, token, "paused")
            pending = "/v1/runs/" + partial["task"]["id"]
            subprocess.run([BIN, "step", "-dir", directory], check=True)
            before = request(url + pending, token)["task"]["steps"]
            check(len(before) == 1, "missing first checkpoint")
            proc.kill()
            proc.wait(timeout=5)
        packet["book"]["rows"] = packet["source"]["rows"]
        for name in ("storage", "api", "client"):
            packet["views"][name] = {"profit": "296.54", "revision": "r18"}
        save(source, packet)
        with server(directory, 2) as (_, url):
            stopped = finish(url, token, pending, "source_changed", 1)
            check(stopped["next"]["status"] == "review" and
                  stopped["task"]["steps"] == before, "mixed revisions")
            replay = request(url + path + "/replay", token)
            check(replay["decision"] == old["next"], "overwrote history")
            retry = submit(url, token, "first", 200)
            check(retry["task"]["steps"] == old["task"]["steps"], "retry reran changed input")
            new = submit(url, token, "corrected")
            fresh = finish(url, token, "/v1/runs/" + new["task"]["id"], "views_matched", 4)
            check(fresh["next"]["status"] == "done" and
                  fresh["task"]["snapshot"] != old["task"]["snapshot"], "did not use correction")
            check(json.loads(source.read_text()) == packet, "agent modified the input")
        print("PASS: perp CLI/HTTP evidence, ACL, kill/restart, revision fence, historical replay, zero model calls")


if __name__ == "__main__":
    main()
