"""Exercise the original eight skills via the compiled HTTP service, including a human vote."""

import json
from pathlib import Path
import subprocess
import tempfile

from restart import BIN, check, request, server


def configure(directory):
    artifacts = directory / "artifacts"
    artifacts.mkdir(mode=0o700)
    # Use a real, freshly produced test report with an independently known
    # package name. Code review receives a file snapshot and does not execute it.
    report = subprocess.run(
        ["go", "test", "-p", "2", "-count=1", "-json", "./agent"],
        check=True, stdout=subprocess.PIPE, timeout=120,
    )
    (artifacts / "tests.ndjson").write_bytes(report.stdout)
    (artifacts / "review.go").write_bytes(Path("agent/registry.go").read_bytes())
    for name in ("tests.ndjson", "review.go"):
        (artifacts / name).chmod(0o600)
    config = directory / "runtime.local.json"
    config.write_text(json.dumps({
        "reports": [{"tenant": "demo", "ref": "build-ok", "name": "tests.ndjson",
                     "packages": ["github.com/kobe148/kea-agent/agent"]}],
        "code": [{"tenant": "demo", "ref": "batch", "name": "review.go"}],
    }))
    config.chmod(0o600)


def main():
    with tempfile.TemporaryDirectory(prefix="kea-scenarios-") as tmp:
        directory = Path(tmp, "state")
        subprocess.run([BIN, "init", "-dir", directory], check=True)
        configure(directory)
        owner = (directory / "owner.token").read_text().strip()
        reviewer = (directory / "reviewer.token").read_text().strip()
        with server(directory, 4) as (_, url):
            def run(skill, ref, reason, **params):
                data = {"skill": skill, "ref": ref, **params}
                result = request(url+"/v1/runs", owner, data, 201,
                                 **{"Idempotency-Key": skill})
                run_id = result["task"]["id"]
                path = url + "/v1/runs/" + run_id
                request(path+"/events", owner)
                current = request(path, owner)
                check(current["next"]["reason"] == reason, skill)
                mode = "export" if skill in ("delivery", "code_review") else "example"
                check(current["task"]["data_mode"] == mode, "wrong source label")
                trace = request(path+"/replay", owner)
                check(trace["decision"] == current["next"], "replay differs")
                check(all(s["state"] == "committed" for s in trace["spans"]),
                      "uncommitted step")
                print(skill, reason, len(trace["spans"]))
                return path, run_id

            run("reconcile", "order-42", "page_api_gap", reported=400, window="2026-06-01")
            run("analytics", "payments", "increase", window="2026-06-01")
            run("knowledge", "runbooks", "cited_passage", question="Redis 复制延迟")
            run("redis", "cache-gap", "cluster_degraded")
            run("websocket", "slow-echo", "slow_echo")
            run("delivery", "build-ok", "tests_passed")
            run("code_review", "batch", "rule_clear")
            path, run_id = run("incident", "checkout", "propose_ticket",
                               window="2026-06-01T12:00:00Z")
            approval = url + "/v1/approvals/" + run_id
            request(approval, owner, expected=404)
            request(path, reviewer, expected=404)
            proposal = request(approval, reviewer)
            check(proposal["action"] == "create_local_ticket", "unexpected action")
            decision = {"version": proposal["version"], "digest": proposal["digest"],
                        "decision": "approve"}
            request(approval, reviewer, {**decision, "version": 1}, 409)
            receipt = request(approval, reviewer, decision)
            check(receipt["ticket_id"] and
                  receipt == request(approval, reviewer, decision), "duplicate effect")
            check(request(path, owner)["action"] == receipt, "missing committed effect")
            check(request(path+"/replay", owner)["decision"]["reason"] == "ticket_created",
                  "incorrect post-approval replay")
            metrics = request(url+"/v1/metrics", owner)
            check(metrics["sample"] == metrics["terminal"] == 8, "denominator")
            check(metrics["statuses"] == {"done": 6, "review": 2}, "terminal statuses")
            check(request(url+"/v1/metrics", reviewer)["sample"] == 0, "scope leak")
            print("PASS: 8 workflows, 1 idempotent ticket, real Go test report, scoped metrics")


if __name__ == "__main__":
    main()
