#!/usr/bin/python3
"""OVH release staging, image verification and bounded retention."""

import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess as sp
import tempfile
import time

HERE = Path(__file__).resolve().parent
DEPLOY = HERE.parent
MANAGED = DEPLOY / "managed"
COMPOSE = Path("/root/sub2api-deploy/docker-compose.yml")
TAG = "sub2api:v0.2.32-gpt62-"
BASE = "sub2api:v0.2.31-gpt62-owner409-b36c48f8"
BASE_ID = "sha256:851d47fdbfd8025e4cddd409f48250e491993e8d0a7fd7a0a9e278077c00a621"
SHA = re.compile("[0-9a-f]{9}")


def run(*args):
    return sp.check_output(args, text=True).strip()


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def image(tag):
    return json.loads(run("docker", "image", "inspect", tag))[0]


def current():
    tags = run("docker", "compose", "-f", COMPOSE, "config", "--images").splitlines()
    versions = [t.removeprefix(TAG) for t in tags if t.startswith(TAG)]
    require(
        len(versions) == 1 and SHA.fullmatch(versions[0]), "Unexpected compose version"
    )
    return versions[0]


def image_hash(tag):
    return run(
        "docker",
        "run",
        "--rm",
        "--network=none",
        "--entrypoint",
        "sha256sum",
        tag,
        "/app/sub2api",
    ).split()[0]


def stage(sha, source, adopt):
    old = current()
    target = MANAGED / sha
    tag = TAG + sha
    require(not target.exists(), "Release already staged")
    require((old == sha) == adopt, "Only adopt can repackage the current release")
    if not adopt:
        require(
            not run("docker", "image", "ls", "-q", tag), "Release tag already exists"
        )
    runtime = image(BASE)
    require(runtime["Id"] == BASE_ID, "Unexpected runtime image")
    with tempfile.TemporaryDirectory(prefix=".build-", dir=MANAGED) as tmp:
        work = Path(tmp)
        result = work / "result"
        result.mkdir()
        binary = result / "sub2api"
        if adopt:
            shutil.copy2(source, binary)
            live = run(
                "docker", "exec", "sub2api", "sha256sum", "/app/sub2api"
            ).split()[0]
            require(digest(binary) == live == image_hash(tag), "Live binary mismatch")
        else:
            sp.run(
                ["bash", HERE / "build.sh", source, sha, old, DEPLOY / "release.git"],
                cwd=work,
                check=True,
            )
            (work / "sub2api").rename(binary)
        checksum = digest(binary)
        version = sp.check_output([binary, "--version"], stderr=sp.STDOUT, text=True)
        require(
            "commit: " + sha in version
            and run(binary, "-graceful-check") == "sub2api-graceful-v1",
            "Invalid version or missing graceful reload support",
        )

        candidate = "sub2api:ovh-check-" + sha
        dockerfile = f"FROM {BASE}\nCOPY --chown=sub2api:sub2api sub2api /app/sub2api\n"
        sp.run(
            [
                "docker",
                "build",
                "--network=none",
                "--pull=false",
                "-q",
                "-t",
                candidate,
                "-f",
                "-",
                result,
            ],
            input=dockerfile,
            text=True,
            check=True,
        )
        try:
            built = image(candidate)
            layers = built["RootFS"]["Layers"]
            require(
                layers[:-1] == runtime["RootFS"]["Layers"],
                "Unexpected additional layers",
            )
            require(image_hash(candidate) == checksum, "Incorrect image executable")
            if adopt:
                original = image(tag)
                require(
                    original["Config"] == built["Config"]
                    and original["RootFS"]["Layers"][: len(layers) - 1] == layers[:-1],
                    "Runtime configuration changed",
                )
            report = MANAGED / (sha + ".qa.log")
            with report.open("w") as log:
                sp.run(
                    ["python3", "-B", HERE / "qa.py", candidate],
                    stdout=log,
                    stderr=sp.STDOUT,
                    check=True,
                )
            require("QA PASSED" in report.read_text(), "QA incomplete")
            report.rename(result / "qa.log")
            require(current() == old, "Production changed during QA")
            manifest = dict(sha=sha, previous=old, binary=checksum, image=built["Id"])
            (result / "manifest.json").write_text(json.dumps(manifest))
            if adopt:
                require(image(tag)["Id"] == original["Id"], "Source tag changed")
                backup = "sub2api:legacy-" + sha
                require(
                    not run("docker", "image", "ls", "-q", backup), "Legacy tag exists"
                )
                run("docker", "tag", original["Id"], backup)
                (result / "live").write_text(str(time.time()))
            result.rename(target)
            try:
                run("docker", "tag", built["Id"], tag)
                require(image(tag)["Id"] == built["Id"], "Tag verification failed")
            except BaseException:
                if adopt:
                    run("docker", "tag", original["Id"], tag)
                raise
            print("Verified", sha, len(layers), "layers", built["Size"], "bytes")
        finally:
            sp.run(["docker", "image", "rm", candidate], stdout=sp.DEVNULL)


def expired(history, live):
    # After a rollback the current version may not be the most recently published one.
    others = sorted((ts, sha) for ts, sha in history if sha != live)
    return [sha for _, sha in others[:-2]]


def cleanup():
    live = current()
    require(
        json.loads(
            run("curl", "-fsS", "--max-time", "4", "http://127.0.0.1:8080/health")
        )["status"]
        == "ok"
        and image_hash(TAG + live)
        == run("docker", "exec", "sub2api", "sha256sum", "/app/sub2api").split()[0],
        "Live image mismatch",
    )
    history = []
    for path in MANAGED.iterdir():
        if (
            SHA.fullmatch(path.name)
            and not path.is_symlink()
            and (path / "live").is_file()
        ):
            history.append((float((path / "live").read_text()), path.name))
    require(any(sha == live for _, sha in history), "Unmanaged production version")
    keep = {live}
    previous = live
    for _ in range(2):
        config = MANAGED / previous / "manifest.json"
        if not config.is_file():
            break
        previous = json.loads(config.read_text())["previous"]
        require(SHA.fullmatch(previous), "Invalid rollback reference")
        if previous in keep:
            break
        keep.add(previous)
    for sha in expired(history, live):
        if sha in keep:
            continue
        path = MANAGED / sha
        data = json.loads((path / "manifest.json").read_text())
        tag = TAG + sha
        require(data["sha"] == sha and current() == live, "Release changed")
        if run("docker", "image", "ls", "-q", tag):
            require(image(tag)["Id"] == data["image"], "Unexpected image ID")
            if run("docker", "ps", "-aq", "--filter", "ancestor=" + tag):
                continue
            run("docker", "image", "rm", tag)
        # Only remove artifacts owned by this tool. Keep the audit and release metadata.
        for name in ("sub2api", "rollback/sub2api"):
            file = path / name
            require(file.resolve() == file, "Symlink in managed path")
            file.unlink(missing_ok=True)
        (path / "live").rename(path / "retired")
        print("Retired", sha)


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser()
    subs = parser.add_subparsers(dest="command", required=True)
    for name in ("build", "adopt"):
        sub = subs.add_parser(name)
        sub.add_argument("sha")
        sub.add_argument("source", type=Path)
    subs.add_parser("gc")
    args = parser.parse_args()
    MANAGED.mkdir(exist_ok=True)
    with (DEPLOY / "ovh-release.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        if args.command == "gc":
            cleanup()
        else:
            require(SHA.fullmatch(args.sha), "Expected nine lower-case hex digits")
            stage(args.sha, args.source.resolve(strict=True), args.command == "adopt")


if __name__ == "__main__":
    main()
