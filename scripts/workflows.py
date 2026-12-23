"""Exercise a real graph across process loss, HTTP retries and approval."""

import json
from pathlib import Path
import subprocess
import tempfile
import time

from restart import BIN, check, request, server


def example(name, *args):
    return json.loads(subprocess.check_output([BIN, "workflow", "-example", name, *args]))


def wait(url, token, status):
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        current = request(url, token)
        if current["status"] == status:
            return current
        time.sleep(.05)
    raise RuntimeError(f"expected {status}, got {current['status']}")


def main():
    with tempfile.TemporaryDirectory(prefix="kea-graph-") as tmp:
        directory = Path(tmp, "state")
        subprocess.run([BIN, "init", "-workflow-examples", "-dir", directory], check=True)
        token = (directory / "owner.token").read_text().strip()
        reviewer = (directory / "reviewer.token").read_text().strip()
        spec = example("settled", "-spec")
        with server(directory, 0) as (proc, url):
            w = request(url + "/v1/workflows", token, spec, 201)
            path = "/v1/workflows/" + w["id"]
            subprocess.run([BIN, "step", "-dir", directory], check=True)
            paused = request(url + path + "/pause", token, {"revision": 1})
            check(paused["tasks"][0]["steps"] == 1 and paused["status"] == "paused", "pause")
            proc.kill()
            proc.wait(timeout=5)
        with server(directory, 3) as (_, url):
            check(request(url + path, token) == paused, "restart changed the snapshot")
            request(url + path, reviewer, expected=404)
            request(url + path + "/resume", token, {"revision": 1}, 409)
            request(url + path + "/resume", token, {"revision": 2})
            settled = wait(url + path, token, "done")
            check(settled["reserved_units"] == 18 and settled["tasks"][0]["attempts"] == 1,
                  "completed parent was repeated")
            check(request(url + "/v1/workflows", token, spec)["id"] == w["id"], "retry")
            for name, units, blocked in (("gap", 2, 4), ("case-42", 5, 3)):
                graph = request(url + "/v1/workflows", token, example(name, "-spec"), 201,
                                **{"Idempotency-Key": name})
                link = url + "/v1/workflows/" + graph["id"]
                complete = wait(link, token, "review")
                local = example(name)
                check(complete["reserved_units"] == units, "unexpected cost")
                check(sum(n["attempts"] == 0 for n in complete["tasks"]) == blocked, "blocked")
                check([n["reason"] for n in complete["tasks"]] ==
                      [n["reason"] for n in local["tasks"]], "offline vs concurrent")
                report = request(link + "/artifact", token)
                request(link + "/artifact", reviewer, expected=404)
                for node in report["tasks"]:
                    trace = request(url + "/v1/runs/" + node["run_id"] + "/replay", token)
                    check(trace["event_checksum"] == node["event_checksum"], "receipt drift")
            incident = {"tasks": [
                {"name": "ticket", "input": {"skill": "incident", "ref": "checkout",
                                               "window": "2026-06-01T12:00:00Z"}},
                {"name": "reference", "needs": ["ticket"],
                 "input": {"skill": "knowledge", "ref": "runbooks", "question": "Redis 复制延迟"}},
            ]}
            w = request(url + "/v1/workflows", token, incident, 201,
                        **{"Idempotency-Key": "incident"})
            link = url + "/v1/workflows/" + w["id"]
            before = wait(link, token, "waiting")
            check(before["tasks"][1]["attempts"] == 0, "premature action")
            offer = url + "/v1/approvals/" + before["tasks"][0]["run_id"]
            request(offer, token, expected=404)
            vote = request(offer, reviewer)
            submit = {"decision": "approve", "version": vote["version"], "digest": vote["digest"]}
            receipt = request(offer, reviewer, submit)
            check(receipt == request(offer, reviewer, submit), "duplicate ticket")
            after = wait(link, token, "done")
            check(after["tasks"][1]["inbox"][0]["reason"] == "ticket_created", "handoff")
    print("PASS: workflow restart, independent diagnostics, branch stop, receipts and two-person gate")


if __name__ == "__main__":
    main()
