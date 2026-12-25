"""Finite CLI acceptance cases. Only synthetic inputs and a local Kea binary."""
from copy import deepcopy
import json
from pathlib import Path
import subprocess
import sys


def sample():
    # 20 events: the 19th value in sorted order is p95. The worst
    # observation is deliberately much slower to catch a p95/max mix-up.
    def series(us):
        return {"series": "ticker-v1", "samples": [
            {"seq": i, "matched": True, "latency_us": 900000 if i == 1 else us}
            for i in range(1, 21)
        ]}
    return {"baseline": series(50000), "candidate": series(30000)}


def expect(binary, args, data, reason, ok=False):
    result = subprocess.run([binary, "check", *args], input=data, capture_output=True, timeout=10)
    if (result.returncode == 0) != ok or b"private-value" in result.stdout + result.stderr:
        raise RuntimeError(f"{reason}: unexpected exit or output")
    if reason is None:
        if result.stdout:
            raise RuntimeError("invalid input yielded a verdict")
        return
    report = json.loads(result.stdout)
    if report["reason"] != reason or report["status"] != ("pass" if ok else "review"):
        raise RuntimeError(f"{reason}: wrong verdict")
    return report


def main(binary):
    ws = ["ws", "-series", "ticker-v1", "-count", "20", "-p95-ms", "30", "-gain-ms", "20"]
    data = sample()

    def encode(obj):
        return json.dumps(obj).encode()

    result = expect(binary, ws, encode(data), "within_target", True)
    if (result["baseline_p95_us"], result["candidate_p95_us"], result["gain_us"]) != (50000, 30000, 20000):
        raise RuntimeError("wrong percentiles")
    for key, value, reason in [
        ("seq", 2, "sequence_mismatch"),
        ("matched", False, "display_mismatch"),
        ("latency_us", 30001, "p95_over_limit"),
    ]:
        other = deepcopy(data)
        other["candidate"]["samples"][-1][key] = value
        expect(binary, ws, encode(other), reason)
    expect(binary, ws[:-1] + ["21"], encode(data), "gain_below_target")
    other = deepcopy(data)
    for side in other.values():
        side["samples"].pop()
    expect(binary, ws, encode(other), "count_mismatch")
    other = deepcopy(data)
    other["candidate"]["series"] = "private-value"
    expect(binary, ws, encode(other), "series_mismatch")
    for bad in (b'{"private-value":', b'{"baseline":null,"baseline":null}',
                b"x" * 524289, encode(data) + b"{}", encode(dict(data, extra=True))):
        expect(binary, ws, bad, None)

    go = ["go", "-packages", "example/pc"]
    events = [
        {"Action": "start"},
        {"Action": "run", "Test": "TestPrice"},
        {"Action": "output", "Output": "private-value"},
        {"Action": "pass", "Test": "TestPrice"},
        {"Action": "pass"},
    ]

    def stream(rows):
        return b"\n".join(encode(dict(row, Package="example/pc")) for row in rows)

    expect(binary, go, stream(events), "tests_passed", True)
    expect(binary, go, stream(events[:-1]), "report_incomplete")
    expect(binary, go[:-1] + ["example/pc,example/ws"], stream(events), "report_incomplete")
    for action, reason in [("skip", "tests_skipped"), ("fail", "tests_failed")]:
        changed = deepcopy(events)
        changed[3]["Action"] = action
        expect(binary, go, stream(changed), reason)
    print("check: paired samples, malformed inputs, required Go packages and output redaction passed")


if __name__ == "__main__":
    if sys.argv[1:] == ["--sample"]:
        print(json.dumps(sample(), indent=2))
    else:
        main(str(Path(sys.argv[1]).resolve()))
