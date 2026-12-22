"""Finite localhost-only burst. Usage: python3 -B scripts/load.py ./bin/kea [128|1024]."""

from concurrent.futures import ThreadPoolExecutor
import http.client
import json
from pathlib import Path
import statistics
import subprocess
import sys
import tempfile
import threading
import time
from urllib.parse import urlsplit

from restart import BIN, check, server

TOTAL = 1000
CLIENTS = 24
WORKERS = 6
CAP = int(sys.argv[2]) if len(sys.argv) > 2 else 128
check(CAP in (128, 1024), "choose a queue capacity of 128 or 1024")


def rss_kib(pid):
    # Use the child PID only. ps reports resident memory in KiB on Linux/macOS.
    return int(subprocess.check_output(
        ["ps", "-o", "rss=", "-p", str(pid)], text=True
    ).strip())


def run(directory, token, proc, url):
    address = urlsplit(url)
    first = rss_kib(proc.pid)
    samples = []
    stop = threading.Event()

    def sample():
        while not stop.wait(0.25):
            samples.append(rss_kib(proc.pid))

    monitor = threading.Thread(target=sample, daemon=True)
    monitor.start()
    headers = {"Authorization": "Bearer " + token, "Content-Type": "application/json"}
    payload = json.dumps({"skill": "reconcile", "ref": "order-42",
                          "window": "2026-06-01", "reported": 400})
    barrier = threading.Barrier(CLIENTS)

    def burst(worker):
        accepted, rejected, latencies = [], 0, []
        conn = http.client.HTTPConnection(address.hostname, address.port, timeout=15)
        try:
            barrier.wait(timeout=15)
            for i in range(worker, TOTAL, CLIENTS):
                start = time.monotonic()
                conn.request("POST", "/v1/runs", payload, {
                    **headers, "Idempotency-Key": f"burst-{i}",
                })
                res = conn.getresponse()
                body = json.load(res)
                latencies.append((time.monotonic()-start)*1000)
                if res.status == 201:
                    accepted.append(body["task"]["id"])
                elif res.status == 429 and res.getheader("Retry-After") == "1":
                    rejected += 1
                else:
                    raise RuntimeError(f"unexpected submission status {res.status}")
        finally:
            conn.close()
        return accepted, rejected, latencies

    started = time.monotonic()
    with ThreadPoolExecutor(CLIENTS) as pool:
        rows = list(pool.map(burst, range(CLIENTS)))
    submit_time = time.monotonic()-started
    ids = [x for accepted, _, _ in rows for x in accepted]
    rejected = sum(n for _, n, _ in rows)
    ms = [x for _, _, latencies in rows for x in latencies]
    check(len(set(ids)) == len(ids) > 0, "missing or duplicate IDs")
    check(len(ids)+rejected == TOTAL, "accounting mismatch")
    if CAP >= TOTAL:
        check(rejected == 0, "admission rejected below configured cap")

    # Check every admitted ID over HTTP. Probe one pending ID at a time
    # rather than polling the entire database at a high frequency.
    conn = http.client.HTTPConnection(address.hostname, address.port, timeout=15)
    end_to_end = []
    try:
        for task_id in ids:
            while True:
                check(time.monotonic()-started < 240, "drain timeout")
                conn.request("GET", "/v1/runs/"+task_id, headers=headers)
                res = conn.getresponse()
                task = json.load(res)
                check(res.status == 200, "missing admitted task")
                if task["next"]["status"] != "ready":
                    break
                time.sleep(0.1)
            check(task["next"]["reason"] == "page_api_gap" and
                  task["next"]["status"] == "done" and
                  task["attempts"] == 3 and task["reserved_units"] == 3,
                  "incorrect completion or duplicate execution")
            end_to_end.append(task["updated_ms"] - task["created_ms"])
    finally:
        conn.close()
        stop.set()
        monitor.join()
    elapsed = time.monotonic()-started
    time.sleep(2)

    def p95(values):
        return round(statistics.quantiles(values, n=100, method="inclusive")[94], 2)

    print(json.dumps({
        "requests": TOTAL, "clients": CLIENTS, "workers": WORKERS, "pending_cap": CAP,
        "admitted": len(ids), "rejected_429": rejected, "verified_done": len(end_to_end),
        "submit_seconds": round(submit_time, 2), "verify_seconds_total": round(elapsed, 2),
        "submit_p95_ms": p95(ms), "run_p95_ms": p95(end_to_end),
        "server_rss_kib": {"start": first, "peak_sample": max(samples+[first]),
                           "after_2s": rss_kib(proc.pid)},
        "sqlite_and_wal_bytes": sum(f.stat().st_size for f in directory.glob("kea.sqlite*")),
    }, sort_keys=True))


def main():
    with tempfile.TemporaryDirectory(prefix="kea-load-") as tmp:
        directory = Path(tmp, "state")
        subprocess.run([BIN, "init", "-dir", directory], check=True, stdout=subprocess.DEVNULL)
        token = (directory / "owner.token").read_text().strip()
        limits = directory / "limits.local.json"
        limits.write_text(json.dumps({"pending": CAP, "tenant_pending": CAP,
                                      "active": WORKERS, "tenant_active": WORKERS}))
        limits.chmod(0o600)
        with server(directory, WORKERS) as (proc, url):
            run(directory, token, proc, url)


if __name__ == "__main__":
    main()
