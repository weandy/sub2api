#!/usr/bin/python3
"""OVH release staging, image verification and bounded retention."""

import argparse
import fcntl
import hashlib
import http.client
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
TRANSACTION = DEPLOY / "ovh-transaction.json"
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


def current(config=None):
    rendered = run(
        "docker",
        "compose",
        "--project-directory",
        COMPOSE.parent,
        "-f",
        config or COMPOSE,
        "config",
        "--format",
        "json",
    )
    tag = json.loads(rendered)["services"]["sub2api"]["image"]
    sha = tag.removeprefix(TAG)
    require(tag.startswith(TAG) and SHA.fullmatch(sha), "Unexpected sub2api image")
    return sha


def rollback_compose(backup, old):
    config = backup / "docker-compose.yml"
    before = config.read_bytes()
    require(
        before.count((TAG + old).encode()) == 1
        and current(config) == old
        and config.read_bytes() == before,
        "Invalid rollback Compose mapping",
    )
    return before


def sync_dir(path):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def atomic_write(path, content, *, expected=None):
    """Persist the contents and the rename before advancing the transaction."""
    out = tempfile.NamedTemporaryFile(dir=path.parent, delete=False)
    temp = Path(out.name)
    try:
        with out:
            out.write(content)
            out.flush()
            if expected is not None:
                shutil.copymode(path, temp)
            os.fsync(out.fileno())
        if expected is not None:
            require(path.read_bytes() == expected, "File changed during update")
        os.replace(temp, path)
        sync_dir(path.parent)
    finally:
        temp.unlink(missing_ok=True)


def manifest(sha, folder=None):
    require(SHA.fullmatch(sha), "Invalid release reference")
    path = folder or MANAGED / sha
    require(path.resolve() == path, "Unexpected release path")
    data = json.loads((path / "manifest.json").read_text())
    require(
        data["sha"] == sha
        and SHA.fullmatch(data["previous"])
        and re.fullmatch("sha256:[0-9a-f]{64}", data["image"])
        and re.fullmatch("[0-9a-f]{64}", data["binary"]),
        "Invalid release metadata",
    )
    return data


def verify_artifact(data):
    sha = data["sha"]
    require(
        digest(MANAGED / sha / "sub2api") == data["binary"]
        and image(TAG + sha)["Id"] == data["image"]
        and image_hash(data["image"]) == data["binary"],
        f"Release artifact mismatch: {sha}",
    )


def installed():
    return run("docker", "exec", "sub2api", "sha256sum", "/app/sub2api").split()[0]


def boot_id():
    conn = http.client.HTTPConnection("127.0.0.1", 8080, timeout=2)
    try:
        conn.request("GET", "/health")
        response = conn.getresponse()
        if response.status == 200 and json.loads(response.read())["status"] == "ok":
            return response.getheader("X-Sub2API-Boot-ID")
    except (OSError, http.client.HTTPException, ValueError, KeyError, TypeError):
        return None
    finally:
        conn.close()


def worker_pids():
    supervisor = run("docker", "inspect", "-f", "{{.State.Pid}}", "sub2api")
    rows = run("docker", "top", "sub2api", "-eo", "pid,ppid,comm").splitlines()[1:]
    return [
        pid
        for pid, parent, cmd in map(str.split, rows)
        if parent == supervisor and cmd == "sub2api"
    ]


def serving(checksum):
    # top includes spawning and draining children. Never infer roles from PID order.
    pids = worker_pids()
    if len(pids) != 1:
        return None
    boot = boot_id()
    try:
        if boot and digest(Path("/proc") / pids[0] / "exe") == checksum:
            if worker_pids() == pids and boot_id() == boot:
                return boot
    except (ProcessLookupError, FileNotFoundError):
        pass
    return None


def verify_live(data, compose):
    sha = data["sha"]
    verify_artifact(data)
    require(
        manifest(sha) == data
        and current() == sha
        and installed() == data["binary"]
        and serving(data["binary"])
        and image(TAG + sha)["Id"] == data["image"]
        and COMPOSE.read_bytes() == compose,
        "Compose, image, installed program or serving worker changed",
    )


def image_hash(tag):
    return run(
        "docker",
        "run",
        "--rm",
        "--pull=never",
        "--network=none",
        "--entrypoint",
        "sha256sum",
        tag,
        "/app/sub2api",
    ).split()[0]


def finish_stage(pending, sha, adopt):
    data = manifest(sha, pending)
    tag = TAG + sha
    require(
        data["previous"] == current()
        and (sha == data["previous"]) == adopt
        and digest(pending / "sub2api") == data["binary"]
        and "QA PASSED" in (pending / "qa.log").read_text().splitlines()
        and image_hash(data["image"]) == data["binary"],
        "Staged build changed or baseline moved",
    )
    existing = image(tag)["Id"] if run("docker", "image", "ls", "-q", tag) else None
    if adopt:
        original = data["original"]
        require(
            existing in (original, data["image"])
            and installed() == data["binary"]
            and serving(data["binary"]),
            "Adoption baseline changed",
        )
        backup = "sub2api:legacy-" + sha
        if not run("docker", "image", "ls", "-q", backup):
            run("docker", "tag", original, backup)
        require(image(backup)["Id"] == original, "Legacy tag changed")
    else:
        require(existing in (None, data["image"]), "Unrelated release tag")
    if existing != data["image"]:
        run("docker", "tag", data["image"], tag)
    require(
        image(tag)["Id"] == data["image"] and current() == data["previous"],
        "Tag or baseline changed",
    )
    pending.rename(MANAGED / sha)
    sync_dir(MANAGED)


def isolate_legacy_orphan(target, data, current_sha, adopt, source):
    # Older releases could have been renamed into place before tagging.
    files = {"manifest.json", "qa.log", "sub2api"}
    sha = data["sha"]
    if adopt:
        # The old installer restored the original tag and left a live marker
        # even when tagging failed. Rebuild and QA against that exact baseline.
        files.add("live")
        original = image("sub2api:legacy-" + sha)["Id"]
        require(
            "original" not in data
            and image(TAG + sha)["Id"] == original
            and digest(source) == data["binary"] == installed() == image_hash(original)
            and serving(data["binary"]),
            "Unknown legacy adoption state",
        )
    require(
        data["previous"] == current_sha
        and (sha == current_sha) == adopt
        and {p.name for p in target.iterdir()} == files
        and digest(target / "sub2api") == data["binary"]
        and "QA PASSED" in (target / "qa.log").read_text().splitlines(),
        "Cannot rebuild an unrecognized or published release",
    )
    target.rename(MANAGED / (".untagged-" + data["sha"]))
    sync_dir(MANAGED)


def stage(sha, source, adopt):
    old = current()
    target = MANAGED / sha
    tag = TAG + sha
    pending = MANAGED / (".staged-" + sha)
    candidate = "sub2api:ovh-check-" + sha
    if pending.exists():
        require(not target.exists(), "Conflicting release directories")
        finish_stage(pending, sha, adopt)
        if (
            run("docker", "image", "ls", "-q", candidate)
            and image(candidate)["Id"] == manifest(sha)["image"]
        ):
            run("docker", "image", "rm", candidate)
        print("Resumed", sha)
        return
    if target.exists():
        data = manifest(sha)
        require(
            (data["previous"] == sha) == adopt and not (target / "retired").exists(),
            "Invalid existing release",
        )
        if (adopt and image(tag)["Id"] != data["image"]) or (
            not adopt and not run("docker", "image", "ls", "-q", tag)
        ):
            source = source.resolve(strict=True)
            require(not source.is_relative_to(target), "Use a separate build input")
            isolate_legacy_orphan(target, data, old, adopt, source)
        else:
            verify_artifact(data)
            print("Already verified", sha)
            return
    require((old == sha) == adopt, "Only adopt can repackage the current release")
    source = source.resolve(strict=True)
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
            require("QA PASSED" in report.read_text().splitlines(), "QA incomplete")
            report.rename(result / "qa.log")
            require(current() == old, "Production changed during QA")
            metadata = dict(sha=sha, previous=old, binary=checksum, image=built["Id"])
            if adopt:
                metadata["original"] = original["Id"]
                (result / "live").write_text(str(time.time()))
            for path in result.iterdir():
                with path.open("r+b") as stream:
                    os.fsync(stream.fileno())
            atomic_write(result / "manifest.json", json.dumps(metadata).encode())
            result.rename(pending)
            sync_dir(MANAGED)
            finish_stage(pending, sha, adopt)
            print("Verified", sha, len(layers), "layers", built["Size"], "bytes")
        finally:
            # Preserve the verified image by tag across failures and retries.
            if not pending.exists():
                sp.run(["docker", "image", "rm", candidate], stdout=sp.DEVNULL)


def expired(history, live):
    # After a rollback the current version may not be the most recently published one.
    others = sorted((ts, sha) for ts, sha in history if sha != live)
    return [sha for _, sha in others[:-2]]


def protect_chain(data):
    keep = set()
    for depth in range(3):
        sha = data["sha"]
        require(
            sha not in keep and (MANAGED / sha / "live").is_file(),
            "Broken rollback chain",
        )
        keep.add(sha)
        if depth:
            verify_artifact(data)
        old = data["previous"]
        if old == sha:
            require(
                sha == "764813cba" or data.get("original"), "Unknown adoption boundary"
            )
            break
        if depth == 2:
            break
        data = manifest(old)
        backup = MANAGED / sha / "rollback"
        require(digest(backup / "sub2api") == data["binary"], "Invalid rollback copy")
        rollback_compose(backup, old)
    return keep


def cleanup(dry_run=False):
    require(not TRANSACTION.exists(), "Pending release transaction")
    compose = COMPOSE.read_bytes()
    live = current()
    data = manifest(live)
    verify_live(data, compose)
    keep = protect_chain(data)
    history = []
    for path in MANAGED.iterdir():
        if SHA.fullmatch(path.name) and (path / "live").is_file():
            require(not path.is_symlink(), "Symlink in release history")
            history.append((float((path / "live").read_text()), path.name))
    plan = []
    for sha in expired(history, live):
        if sha in keep:
            continue
        record = manifest(sha)
        path = MANAGED / sha
        files = [path / "sub2api", path / "rollback/sub2api"]
        require(all(f.resolve() == f for f in files), "Symlink in managed path")
        tag = TAG + sha
        if run("docker", "image", "ls", "-q", tag):
            require(image(tag)["Id"] == record["image"], "Unexpected image ID")
            if run("docker", "ps", "-aq", "--filter", "ancestor=" + tag):
                continue
        plan.append((record, files))
    print(
        "Verified",
        live,
        "protected",
        sorted(keep),
        "retire",
        [x["sha"] for x, _ in plan],
    )
    if dry_run:
        return
    for record, files in plan:
        verify_live(data, compose)
        sha = record["sha"]
        tag = TAG + sha
        require(not TRANSACTION.exists() and manifest(sha) == record, "Release changed")
        if run("docker", "image", "ls", "-q", tag):
            require(image(tag)["Id"] == record["image"], "Image tag changed")
            if run("docker", "ps", "-aq", "--filter", "ancestor=" + tag):
                continue
            run("docker", "image", "rm", tag)
        for file in files:
            file.unlink(missing_ok=True)
        path = MANAGED / sha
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
    subs.add_parser("gc").add_argument("--dry-run", action="store_true")
    args = parser.parse_args()
    MANAGED.mkdir(exist_ok=True)
    with (DEPLOY / "ovh-release.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        if args.command == "gc":
            cleanup(args.dry_run)
        else:
            require(not TRANSACTION.exists(), "Run release recover first")
            require(SHA.fullmatch(args.sha), "Expected nine lower-case hex digits")
            stage(args.sha, args.source, args.command == "adopt")


if __name__ == "__main__":
    main()
