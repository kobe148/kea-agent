"""Run a finite, synthetic cost comparison. No clock loop or live data."""

from datetime import datetime, timezone
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

from restart import BIN, check, request, server
from workflows import example, wait


def record(mode, name, graph):
    tasks = graph["tasks"]
    keys = ("model_attempts", "input_tokens", "output_tokens", "rule_fallbacks",
            "unsettled_plans", "request_bytes")
    usage = {key: sum(t["usage"].get(key, 0) for t in tasks) for key in keys}
    check(not usage["rule_fallbacks"] and not usage["unsettled_plans"], "incomplete routing")
    if mode == "rules" or name in ("health", "ci", "perp"):
        check(not any(usage.values()), "unexpected model use")
    else:
        check(usage["model_attempts"] and usage["input_tokens"] and usage["output_tokens"],
              "missing local model usage")
    # Compare outcomes without volatile IDs, timings or generated text.
    results = [(t["name"], t["status"], t.get("reason", "")) for t in tasks]
    print(json.dumps({"planner": mode, "case": name, "status": graph["status"],
                      "units": graph["reserved_units"], **usage}))
    return graph["status"], results


def single(skill, ref, window, **extra):
    return {"tasks": [{"name": "check", "input": {
        "skill": skill, "ref": ref, "window": window, **extra,
    }}]}


def exercise(root, address=None):
    mode = "local" if address else "rules"
    state = root / mode
    subprocess.run([BIN, "init", "-workflow-examples", "-dir", state],
                   check=True, stdout=subprocess.DEVNULL)
    if address:
        # The caller starts a temporary offline model on a literal loopback
        # port. One request at a time. Avoid rate-limit noise in this trial.
        route = {"url": "http://" + address + "/v1/chat/completions",
                 "model": "kea-local", "parallel": 1, "per_second": 100,
                 "timeout_ms": 4000, "price": {"input_nano_usd": 0, "output_nano_usd": 0}}
        config = state / "runtime.local.json"
        config.write_text(json.dumps({"models": [route], "rule_fallback": False}))
        config.chmod(0o600)
    token = (state / "owner.token").read_text().strip()
    config = state / "triggers.local.json"
    shutil.copyfile(Path(__file__).resolve().parents[1] / "examples/triggers.json", config)
    config.chmod(0o600)
    outcomes = {}
    with server(state, 1) as (_, url):
        check(request(url + "/v1/session", token)["planner_configured"] == bool(address),
              "wrong planner configuration")
        graphs = url + "/v1/workflows"
        # Manually deliver each template once, plus three identical retries.
        slot = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        for name, payload, status in [
            ("health", {"scheduled_for": slot}, "done"),
            ("ci", {"event_id": "test.job-42"}, "review"),
        ]:
            endpoint = url + "/v1/triggers/" + name
            receipt = request(endpoint, token, payload, expected=201)
            for _ in range(3):
                check(request(endpoint, token, payload)["id"] == receipt["id"], "duplicate delivery")
            graph = wait(graphs + "/" + receipt["id"], token, status)
            outcomes[name] = record(mode, name, graph)
        check(len(request(graphs, token)) == 2, "eight deliveries must create two graphs")

        for name, spec, status in [
            ("perp", example("settled", "-spec"), "done"),
            ("incident_ok", single("incident", "checkout", "2026-06-01T12:05:00Z"), "done"),
            ("incident_alert", single("incident", "checkout", "2026-06-01T12:00:00Z"), "waiting"),
            ("reconcile", single("reconcile", "order-42", "2026-06-01", reported=400), "done"),
        ]:
            headers = {"Idempotency-Key": name}
            receipt = request(graphs, token, spec, 201, **headers)
            graph = wait(graphs + "/" + receipt["id"], token, status)
            retry = request(graphs, token, spec, 200, **headers)
            check(retry["id"] == graph["id"] and retry["reserved_units"] == graph["reserved_units"],
                  "retry created a new graph or changed its reservation")
            outcomes[name] = record(mode, name, graph)
    return outcomes


def compare(address=None):
    with tempfile.TemporaryDirectory(prefix="kea-cost-") as work:
        root = Path(work)
        baseline = exercise(root)
        if address:
            check(exercise(root, address) == baseline, "different business outcome")
        print("PASS: six synthetic workflows, idempotent retries, no approval issued")


if __name__ == "__main__":
    if len(sys.argv) != 2:
        raise SystemExit("usage: bot_cost.py ./bin/kea")
    compare()
