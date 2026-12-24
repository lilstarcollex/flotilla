"""Offline test harness. Host responsibilities: fetch pinned inputs, copy files and invoke Docker."""
import argparse
import hashlib
import json
from pathlib import Path
import subprocess
import shutil
import tempfile
import time
import uuid

ROOT = Path(__file__).resolve().parents[1]
LAB = ROOT / "lab"
CACHE = ROOT / ".lab"
IMAGE = "flotilla-lab:local"


def docker(*args, **kwargs):
    return subprocess.run(["docker", *args], check=True, **kwargs)


def build_image(offline):
    locked = json.loads((LAB / "lock.json").read_text(encoding="utf-8"))
    for name, info in locked.items():
        local = CACHE / name
        if not local.exists() and not offline:
            local.parent.mkdir(exist_ok=True, parents=True)
            partial = local.with_suffix(".part")
            subprocess.run(["curl", "--fail", "--location", "--proto", "=https",
                            "--retry", "2", "--output", str(partial), info["url"]], check=True)
            if hashlib.sha256(partial.read_bytes()).hexdigest() != info["sha256"]:
                raise RuntimeError(f"Digest mismatch: {name}")
            partial.replace(local)
        if not local.exists() or hashlib.sha256(local.read_bytes()).hexdigest() != info["sha256"]:
            raise RuntimeError(f"Missing or changed input: {local}")
    # Restrict the context to verified inputs. No workspace credentials or mounts.
    with tempfile.TemporaryDirectory(dir=CACHE, prefix="build-") as directory:
        context = Path(directory)
        shutil.copyfile(LAB / "Dockerfile", context / "Dockerfile")
        for name in locked:
            target = context / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(CACHE / name, target)
        docker("build", "--network", "none", "-t", IMAGE, str(context))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--offline", action="store_true", help="require all downloads in .lab")
    parser.add_argument("--reuse-image", action="store_true", help="use an existing flotilla-lab:local")
    parser.add_argument("--suite", choices=["all", "quick", "tune", "matrix", "cc", "recovery"], default="all")
    args = parser.parse_args()
    if not args.reuse_image:
        build_image(args.offline)
    name = "flotilla-" + uuid.uuid4().hex[:12]
    dest = CACHE / (time.strftime("%Y%m%d-%H%M%S-") + name)
    dest.mkdir(parents=True)
    print(f"Output directory: {dest}", flush=True)
    docker("run", "-d", "--init", "--name", name, "--network", "none",
           "--sysctl", "net.ipv4.ip_forward=1", "--cap-add", "NET_ADMIN",
           "--cap-add", "SYS_ADMIN", "--device", "/dev/net/tun", "--memory", "3g",
           "--cpus", "4", "--pids-limit", "512", IMAGE, "sleep", "10800")
    try:
        for path in ["cmd", "go.mod", "lab"]:
            docker("cp", str(ROOT / path), name + ":/src/")
        docker("exec", name, "mkdir", "/out")

        def execute(label, command):
            print(f"Running {label}", flush=True)
            with (dest / (label + ".log")).open("wb") as stream:
                docker("exec", name, "sh", "-ec", command, stdout=stream, stderr=subprocess.STDOUT)

        execute("checks", "sh lab/check.sh")
        docker("cp", name + ":/bin/flotilla", str(dest / "flotilla-linux-amd64"))
        if args.suite in ("quick", "all"):
            execute("integration", "OUT=/out/integration sh lab/integration.sh")
            execute("nonroot", "OUT=/out/nonroot sh lab/nonroot.sh")
        if args.suite in ("recovery", "all"):
            execute("recovery", "OUT=/out/recovery sh lab/recovery.sh")
        if args.suite in ("tune", "all"):
            execute("tune", "OUT=/out/tune MODE=tune DURATION=3 PINGS=20 sh lab/bench.sh && go run ./lab/report /out/tune")
        if args.suite in ("matrix", "all"):
            execute("matrix", "OUT=/out/matrix sh lab/bench.sh && go run ./lab/report /out/matrix")
        if args.suite in ("cc", "all"):
            execute("cc", "OUT=/out/cc MODE=cc sh lab/bench.sh && go run ./lab/report /out/cc")
    finally:
        try:
            docker("cp", name + ":/out/.", str(dest))
        finally:
            docker("rm", "-f", name)


if __name__ == "__main__":
    main()
