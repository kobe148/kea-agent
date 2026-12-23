"""Run the offline Perp DAG in a disposable, constrained Linux container.

The service itself has no Docker access. Only the local operator runs this
launcher. The sole host mount is a freshly compiled, read-only Kea binary.
"""

import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

DOCKER = ["docker", "--host", "unix:///var/run/docker.sock"]
LIMIT = 512 << 10


def docker(*args, data=None, timeout=15):
    return subprocess.run([*DOCKER, *args], input=data, capture_output=True,
                          timeout=timeout, check=True).stdout


def inspect(container):
    return json.loads(docker("inspect", "--type=container", container))[0]


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def run(binary, image_id, args, data):
    # Use the inspected image ID. A tag update between create and start
    # cannot silently change the runtime. Never pull, publish ports, mount a
    # Docker socket, pass through secrets or bind a business data directory.
    cid = docker(
        "create", "--pull=never", "--interactive", "--network=none", "--read-only",
        "--user=65534:65534", "--cap-drop=ALL", "--security-opt=no-new-privileges",
        "--pids-limit=48", "--cpus=0.5", "--memory=128m", "--memory-swap=128m",
        "--tmpfs=/tmp:rw,noexec,nosuid,nodev,size=32m,mode=1777",
        "--mount", f"type=bind,src={binary},dst=/kea,readonly",
        "--workdir=/tmp", "--env=HOME=/tmp", "--env=GOMAXPROCS=2", "--env=GOMEMLIMIT=64MiB",
        "--entrypoint=/kea", image_id, "workflow", *args,
    ).decode().strip()
    require(re.fullmatch("[0-9a-f]{64}", cid), "unexpected container ID")
    try:
        spec = inspect(cid)
        limits = spec["HostConfig"]
        mounts = spec["Mounts"]
        require(spec["Image"] == image_id and spec["Config"]["User"] == "65534:65534" and
                limits["NetworkMode"] == "none" and limits["ReadonlyRootfs"] and
                not limits["Privileged"] and limits["PidsLimit"] == 48 and
                limits["NanoCpus"] == 500000000 and limits["Memory"] == 128 << 20 and
                limits["MemorySwap"] == limits["Memory"] and "ALL" in limits["CapDrop"] and
                any(x.startswith("no-new-privileges") for x in limits["SecurityOpt"]) and
                "noexec" in limits["Tmpfs"]["/tmp"] and len(mounts) == 1 and
                mounts[0]["Destination"] == "/kea" and not mounts[0]["RW"],
                "container policy mismatch before launch")
        output = docker("start", "-ai", cid, data=data, timeout=30)
        state = inspect(cid)["State"]
        require(state["Status"] == "exited" and state["ExitCode"] == 0 and not state["OOMKilled"],
                "agent did not exit cleanly")
        return json.loads(output)
    finally:
        # Scope cleanup to the ID returned by this creation, including timeout.
        # Never enumerate and remove other tasks by prefix or image name.
        docker("rm", "--force", "--volumes", cid)
        require(not docker("ps", "-aq", "--filter", "id="+cid).strip(), "container not reclaimed")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    group = parser.add_mutually_exclusive_group()
    group.add_argument("--file", type=Path, help="one approved local kea.perp/v1 file")
    group.add_argument("--example", choices=["settled", "gap", "case-42"])
    group.add_argument("--verify", action="store_true", help="run all three bounded examples")
    opts = parser.parse_args()
    data = b""
    if opts.file is not None:
        require(not opts.file.is_symlink() and opts.file.is_file(), "expected a regular file")
        with opts.file.open("rb") as f:
            data = f.read(LIMIT+1)
        require(0 < len(data) <= LIMIT, "input size out of bounds")

    metadata = json.loads(docker("image", "inspect", "alpine:3.23"))[0]
    require(metadata["Os"] == "linux" and metadata["Architecture"] in ("arm64", "amd64"),
            "compatible local alpine:3.23 image required")
    with tempfile.TemporaryDirectory(prefix="kea-sandbox-") as folder:
        binary = Path(folder, "kea").resolve()
        # Build before reading business data inside the isolated task. Disable
        # downloads so missing local dependencies fail rather than reach out.
        env = dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH=metadata["Architecture"],
                   GOPROXY="off", GOTOOLCHAIN="local", GOMAXPROCS="2", GOWORK="off")
        subprocess.run(["go", "build", "-p", "2", "-trimpath", "-o", binary, "./cmd/kea"],
                       env=env, timeout=300, check=True)
        binary.chmod(0o555)
        if opts.verify:
            for name, status, units in (("gap", "review", 2), ("case-42", "review", 5), ("settled", "done", 18)):
                result = run(binary, metadata["Id"], ["-example", name], b"")
                require((result["status"], result["reserved_units"]) == (status, units), "wrong outcome")
            print("PASS: three isolated graphs, no network, 0.5 CPU, 128 MiB, read-only root and cleanup")
        else:
            args = ["-file", "-"] if data else ["-example", opts.example or "settled"]
            result = run(binary, metadata["Id"], args, data)
            print(json.dumps(result, ensure_ascii=False))
            if result["status"] != "done":
                sys.exit(1)


if __name__ == "__main__":
    main()
