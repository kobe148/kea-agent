"""Kill a live worker while its planning request is on the wire, then recover."""

from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import subprocess
import tempfile
import threading
import time

from restart import BIN, check, request, server


def main():
    entered = threading.Event()
    release = threading.Event()
    attempts = []

    class Planner(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_POST(self):
            payload = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            attempts.append(json.loads(payload["messages"][-1]["content"]))
            if len(attempts) == 1:
                entered.set()
                release.wait(10)
                return
            reply = json.dumps({
                "choices": [{"finish_reason": "stop",
                             "message": {"content": '{"tool":"page"}'}}],
                "usage": {"prompt_tokens": 41, "completion_tokens": 6},
            }).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(reply)))
            self.end_headers()
            self.wfile.write(reply)

    with ThreadingHTTPServer(("127.0.0.1", 0), Planner) as planner, \
            tempfile.TemporaryDirectory(prefix="kea-kill-") as tmp:
        thread = threading.Thread(target=planner.serve_forever, daemon=True)
        thread.start()
        try:
            directory = Path(tmp, "state")
            subprocess.run([BIN, "init", "-dir", directory], check=True)
            token = (directory / "owner.token").read_text().strip()
            config = directory / "runtime.local.json"
            config.write_text(json.dumps({"models": [{
                "model": "test", "url": f"http://127.0.0.1:{planner.server_port}/chat",
                "parallel": 1, "per_second": 1, "timeout_ms": 4000,
                "price": {"input_nano_usd": 1000, "output_nano_usd": 2000},
            }]}))
            config.chmod(0o600)
            payload = {"skill": "reconcile", "ref": "order-42",
                       "window": "2026-06-01", "reported": 400}
            with server(directory, 1) as (proc, url):
                run = request(url+"/v1/runs", token, payload, 201)
                path = "/v1/runs/" + run["task"]["id"]
                check(entered.wait(4), "planner not invoked")
                proc.kill()
                proc.wait(timeout=3)
                release.set()

            started = time.monotonic()
            with server(directory, 3) as (_, url):
                before = request(url + path, token)
                check(before["attempts"] == 1 and before["reserved_units"] == 9,
                      "lost precharge")
                check(not before["task"]["steps"], "unverified result was committed")
                request(url + path + "/events", token)
                after = request(url + path, token)
                trace = request(url + path + "/replay", token)
                check(len(attempts) == 2 and attempts[0] == attempts[1], "unexpected retry")
                check("order-42" not in json.dumps(attempts), "leaked resource identifier")
                check(after["attempts"] == 4 and after["reserved_units"] == 20,
                      "lost crash budget")
                check(after["next"]["reason"] == "page_api_gap", "incorrect result")
                check([s["state"] for s in trace["spans"]] == [
                    "superseded", "committed", "committed", "committed",
                ], "unknown worker state")
                check(trace["usage"]["estimated_nano_usd"] == 53000, "bad estimate")
                check(trace["usage"]["unsettled_plans"] == 1, "lost unobserved cost")
                print("PASS: killed in-flight worker, recovered in",
                      round(time.monotonic()-started, 2), "seconds, 20 units reserved,",
                      "4 attempts, 3 committed steps")
        finally:
            release.set()
            planner.shutdown()
            thread.join()


if __name__ == "__main__":
    main()
