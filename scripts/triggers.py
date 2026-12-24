"""Deliver individual synthetic events to a loopback test instance. No timers are installed."""

from datetime import datetime, timezone
import hashlib
import json
import secrets
from pathlib import Path
import subprocess
import tempfile
import time

from restart import BIN, check, request, server
from scenarios import configure
from workflows import wait


def main():
    with tempfile.TemporaryDirectory(prefix="kea-delivery-") as tmp:
        work = Path(tmp, "service")
        subprocess.run([BIN, "init", "-dir", work], check=True)
        owner = (work / "owner.token").read_text().strip()
        reviewer = (work / "reviewer.token").read_text().strip()
        event = {"event_id": "test.job-27"}
        path = "/v1/triggers/ci"
        with server(work, 0) as (_, url):
            request(url + path, owner, event, expected=404)

        # A real fresh go test report plus one copy of an existing Go file.
        # The example alone is synthetic. Configure replaces both bindings.
        configure(work)
        rules = json.loads(Path("examples/triggers.json").read_text())
        config = work / "triggers.local.json"
        config.write_text(json.dumps(rules))
        config.chmod(0o600)
        # The producer never receives an operator credential. Only the
        # digest of this synthetic, per-template token is stored in Kea.
        adapter = secrets.token_urlsafe(32)
        access = work / "access.local.json"
        accounts = json.loads(access.read_text())
        accounts[0]["delivery_tokens"] = [
            {"trigger": "ci", "token_sha256": hashlib.sha256(adapter.encode()).hexdigest()}
        ]
        access.write_text(json.dumps(accounts))
        with server(work, 0) as (proc, url):
            request(url + path, "invalid", event, expected=401)
            request(url + path, reviewer, event, expected=404)
            for payload in [{}, {**event, "actor": "other"}, {**event, "tasks": []},
                            {**event, "question": "untrusted"}, {"event_id": "../bad"}]:
                request(url + path, owner, payload, expected=400)
            for route in ["/v1/session", "/v1/workflows", "/v1/approvals", "/v1/metrics"]:
                request(url + route, adapter, expected=401)
            request(url + "/v1/runs", adapter, {}, expected=401)
            request(url + "/v1/triggers/health", adapter, event, expected=401)
            created = request(url + path, adapter, event, expected=201)
            request(url + "/v1/workflows/" + created["id"], adapter, expected=401)
            check(set(created) == {"id", "origin", "status"}, "excessive response")
            check(created["origin"] == {"name": "ci", "kind": "event"}, "origin missing")
            proc.kill()
            proc.wait(timeout=5)
        with server(work, 2) as (_, url):
            retry = request(url + path, adapter, event)
            check(request(url + path, owner, event)["id"] == retry["id"], "different owner scope")
            check(created["id"] == retry["id"], "duplicate after restart")
            link = url + "/v1/workflows/" + created["id"]
            done = wait(link, owner, "done")
            check(done["origin"] == created["origin"], "origin lost")
            check([n["reason"] for n in done["tasks"]] == ["tests_passed", "rule_clear"],
                  "report and review mismatch")
            check(all(n["data_mode"] == "export" for n in done["tasks"]), "unexpected examples")
            request(link, reviewer, expected=404)
            # A slot can turn over during any HTTP request. Keep the original
            # timestamp for all retries, and use only the current slot for a first delivery.
            endpoint = url + "/v1/triggers/health"
            request(endpoint, owner, event, expected=400)
            period = rules[1]["every_minutes"] * 60
            remaining = period - time.time() % period
            if remaining < 2:
                time.sleep(remaining + .05)
            tick = {"scheduled_for": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")}
            launched = request(endpoint, owner, tick, expected=201)
            again = request(endpoint, owner, tick)
            check(again["id"] == launched["id"] and "slot_utc" in again["origin"], "duplicate slot")
            health = wait(url + "/v1/workflows/" + launched["id"], owner, "done")
            check(health["reserved_units"] == 2, "extra check")
            check(len(request(url + "/v1/workflows", owner)) == 2, "duplicate graph")

        rules[0]["workflow"]["tasks"][1]["input"]["ref"] = "scoped"
        config.write_text(json.dumps(rules))
        with server(work, 0) as (_, url):
            request(url + path, owner, event, expected=409)
            check(len(request(url + "/v1/workflows", owner)) == 2, "conflicting retry")
        print("PASS: event and interval deduplication, real test report, restart, scope and policy drift")


if __name__ == "__main__":
    main()
