"""Run the synthetic evaluation through a pinned, user-supplied llama-server."""

import json
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import time

from restart import HTTP


def main():
    compare = sys.argv[4:] == ["--skill-check"]
    bots = sys.argv[4:] == ["--bot-check"]
    if len(sys.argv) != 4 and not (compare or bots):
        raise SystemExit("usage: local-model.py ./bin/kea /path/llama-server /path/model.gguf [--skill-check | --bot-check]")
    kea, binary, model = (str(Path(x).resolve(strict=True)) for x in sys.argv[1:4])
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        address = "127.0.0.1:" + str(sock.getsockname()[1])
    with tempfile.TemporaryDirectory(prefix="kea-model-") as work:
        cmd = [binary, "-m", model, "-a", "kea-local", "--host", "127.0.0.1",
               "--port", address.split(":")[1], "-c", "2048", "-t", "2",
               "-tb", "2", "-np", "1", "-dev", "none", "-ngl", "0",
               "--offline", "--no-ui", "--seed", "1", "--temp", "0"]
        proc = subprocess.Popen(cmd, cwd=work, stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL)
        try:
            for _ in range(120):
                if proc.poll() is not None:
                    raise SystemExit("local model process exited during startup")
                try:
                    with HTTP.open("http://" + address + "/health", timeout=1) as r:
                        if r.status == 200:
                            break
                except OSError:
                    pass
                time.sleep(0.25)
            else:
                raise SystemExit("model startup timeout")
            if bots:
                from bot_cost import compare as compare_cost
                compare_cost(address)
                return
            if compare:
                # Only synthetic inputs are used. The Go test compares the real
                # HTTP payload and model-reported usage at four catalog sizes.
                subprocess.run(["go", "test", "-p", "1", "-v", "-count=1", "./gateway",
                                "-run", "^TestSkillCatalogIsolation$", "-args",
                                "-kea-local-planner=" + address],
                               cwd=Path(__file__).resolve().parent.parent, check=True, timeout=90)
            res = subprocess.run([kea, "eval", "-local-planner", address],
                                 cwd=work, capture_output=True, timeout=240)
            if not res.stdout:
                raise SystemExit("Kea produced no evaluation report")
            report = json.loads(res.stdout)
            usage = [r["usage"] for r in report["results"]]
            stats = {k: sum(u.get(k, 0) for u in usage) for k in
                     ("model_attempts", "input_tokens", "output_tokens", "rule_fallbacks",
                      "prompt_bytes", "request_bytes")}
            failures = [r["name"] for r in report["results"] if r["failures"]]
            print(json.dumps({"total": report["total"], "passed": report["passed"],
                              "failures": failures, **stats}))
            if (res.returncode or failures or not stats["model_attempts"]
                    or stats["rule_fallbacks"]):
                raise SystemExit("local planner evaluation failed")
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()


if __name__ == "__main__":
    main()
