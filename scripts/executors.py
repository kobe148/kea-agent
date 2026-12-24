"""Exercise process and workspace boundaries with two offline CLI doubles."""

import hashlib
import json
import os
from pathlib import Path
import secrets
import subprocess
import tempfile
import time

from restart import BIN, check, request, server

SOURCE = b"package demo\n// PRIVATE_SOURCE_MARKER\nfunc Read() int { return 42 }\n"


def save(path, content):
    path.write_text(json.dumps(content))
    path.chmod(0o600)


def fixture(directory):
    folder = directory / "artifacts"
    folder.mkdir(mode=0o700)
    (folder / "sample.go").write_bytes(SOURCE)
    (folder / "sample.go").chmod(0o600)
    accounts = json.loads((directory / "access.local.json").read_bytes())
    bindings = []
    for ref, provider, action in (
        ("first", "codex", """echo '{"verdict":"clear","finding":"none"}'"""),
        ("second", "claude", """echo '{"verdict":"review","finding":"resources"}'"""),
        ("stalled", "claude", "sleep 20"),
        ("bad", "codex", """echo '{"verdict":"clear","finding":"none","private":"RAW_MARKER"}'"""),
    ):
        cli = directory / (ref + "-fixture")
        cli.write_text("""#!/bin/sh
set -eu
test -z "${KEA_UNRELATED_SECRET-}"
grep -q PRIVATE_SOURCE_MARKER
echo RAW_MARKER >&2
echo temporary > generated.txt
"""+action+"\n")
        cli.chmod(0o700)
        accounts[0]["read"].append({"skill": "agent_review", "ref": ref})
        bindings.append({"tenant": "demo", "ref": ref, "name": "sample.go",
                         "sha256": hashlib.sha256(SOURCE).hexdigest(),
                         "provider": provider, "binary": str(cli), "auth": "api_key",
                         "timeout_ms": 1000 if ref == "stalled" else 5000})
    save(directory / "access.local.json", accounts)
    save(directory / "runtime.local.json", {"agent_reviews": bindings})


def main():
    # These variables belong only to the disposable service in this test.
    os.environ["KEA_CODEX_API_KEY"] = "LOCAL_CREDENTIAL_MARKER"
    os.environ["KEA_CLAUDE_API_KEY"] = "LOCAL_CREDENTIAL_MARKER"
    os.environ["KEA_UNRELATED_SECRET"] = secrets.token_urlsafe(32)
    with tempfile.TemporaryDirectory(prefix="kea-executors-") as tmp:
        directory = Path(tmp, "state")
        subprocess.run([BIN, "init", "-dir", directory], check=True)
        token = (directory / "owner.token").read_text().strip()
        fixture(directory)
        with server(directory, 3) as (_, url):
            def operation(ref):
                return {"skill": "agent_review", "ref": ref}

            request(url+"/v1/runs", token, {**operation("first"), "question": "new prompt"}, 400)
            request(url+"/v1/runs", token, {**operation("first"), "binary": "/other"}, 400)
            spec = {"tasks": [{"name": "one", "input": operation("first")},
                              {"name": "two", "input": operation("second"), "needs": ["one"]}]}
            w = request(url+"/v1/workflows", token, spec, 201)
            path = "/v1/workflows/"+w["id"]
            deadline = time.monotonic()+10
            while w["status"] == "running" and time.monotonic() < deadline:
                time.sleep(.05)
                w = request(url+path, token)
            check(w["status"] == "review" and w["reserved_units"] == 18, "delegation budget")
            check([n["reason"] for n in w["tasks"]] == ["advisory_clear", "advisory_resources"], "verdict")
            for n in w["tasks"]:
                check(n["process"]["workspace"] == "released" and n["process"]["state"] == "exited",
                      "incorrect lifecycle")
                check(n["usage"]["unpriced_delegations"] == 1, "unknown usage reported free")
            for name, reason in (("stalled", "timeout"), ("bad", "invalid_evidence")):
                run = request(url+"/v1/runs", token, operation(name), 201, **{"Idempotency-Key": name})
                link = url + "/v1/runs/" + run["task"]["id"]
                request(link+"/events", token)
                run = request(link, token)
                check(run["next"]["reason"] == reason and run["attempts"] == 1, "failure handling")
                check(run["process"]["workspace"] == "released" and not run["task"]["steps"], "partial result")
            check(not list((directory/"workspaces").iterdir()), "stale workspaces")
            outcome = request(url+path+"/artifact", token)
        for filename in directory.glob("kea.sqlite*"):
            check(b"_MARKER" not in filename.read_bytes(), "leaked source, credential or CLI output")
        # An operator edit without a new approved digest must prevent startup.
        (directory / "artifacts" / "sample.go").write_bytes(SOURCE+b"// changed")
        failed = subprocess.run([BIN, "step", "-dir", directory], capture_output=True, timeout=10)
        check(failed.returncode != 0 and b"_MARKER" not in failed.stderr, "changed export accepted")
        save(directory / "runtime.local.json", {})
        with server(directory, 1) as (_, url):
            check(request(url+path+"/artifact", token) == outcome, "historical artifact changed")
            request(url+"/v1/runs", token, operation("first"), 403)
    print("PASS: two offline agent CLIs, timeout, output validation, private workspace and disabled replay")


if __name__ == "__main__":
    main()
