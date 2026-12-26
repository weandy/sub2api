#!/usr/bin/python3
"""Promote a QA-verified build or roll back its exact Compose and binary pair."""

import fcntl
import http.client
import json
import os
from pathlib import Path
import shutil
import subprocess as sp
import sys
import tempfile
import threading
import time

from release import (
    COMPOSE,
    DEPLOY,
    MANAGED,
    SHA,
    TAG,
    current,
    digest,
    image,
    image_hash,
    require,
    run,
)


def active():
    supervisor = run("docker", "inspect", "-f", "{{.State.Pid}}", "sub2api")
    workers = run("docker", "top", "sub2api", "-eo", "pid,ppid,comm").splitlines()[1:]
    return [
        digest(Path("/proc") / pid / "exe")
        for pid, parent, cmd in map(str.split, workers)
        if parent == supervisor and cmd == "sub2api"
    ]


def installed():
    return run("docker", "exec", "sub2api", "sha256sum", "/app/sub2api").split()[0]


def healthy():
    c = http.client.HTTPConnection("127.0.0.1", 8080, timeout=2)
    try:
        c.request("GET", "/health")
        response = c.getresponse()
        return response.status == 200 and json.loads(response.read())["status"] == "ok"
    except (OSError, http.client.HTTPException, ValueError, KeyError):
        return False
    finally:
        c.close()


def setcompose(content, sha):
    with tempfile.NamedTemporaryFile(dir=COMPOSE.parent, delete=False) as out:
        tmp = Path(out.name)
        out.write(content)
    try:
        shutil.copystat(COMPOSE, tmp)
        os.replace(tmp, COMPOSE)
        run("docker", "compose", "-f", COMPOSE, "config", "-q")
        require(current() == sha, "Compose validation failed")
    finally:
        tmp.unlink(missing_ok=True)


def swap(binary, sha, checksum):
    sp.run(
        ["bash", DEPLOY / "swap.sh", "sub2api", binary, sha, "8080"],
        check=True,
        timeout=100,
    )
    time.sleep(2)
    require(
        healthy() and installed() == checksum and checksum in active(), "Reload failed"
    )


def promote(sha, manual):
    folder = MANAGED / sha
    staged = json.loads((folder / "manifest.json").read_text())
    old = staged["previous"]
    require(
        sha == staged["sha"] and SHA.fullmatch(old) and old != sha, "Invalid release"
    )
    backup = folder / "rollback"
    prior = backup / "sub2api"
    binary = folder / "sub2api"
    before = (backup / "docker-compose.yml" if manual else COMPOSE).read_bytes()
    require(before.count((TAG + old).encode()) == 1, "Compose baseline mismatch")
    after = before.replace((TAG + old).encode(), (TAG + sha).encode())
    oldhash = image_hash(TAG + old)

    def restore():
        require(
            digest(prior) == oldhash
            and COMPOSE.read_bytes() in (before, after)
            and installed() in (oldhash, staged["binary"]),
            "Rollback baseline mismatch",
        )
        setcompose(before, old)
        if installed() != oldhash or oldhash not in active():
            swap(prior, old, oldhash)
        require(healthy() and oldhash in active(), "Rollback health check failed")
        (folder / "rolled-back").write_text(str(time.time()))

    if manual:
        restore()
        return
    require(
        current() == old
        and healthy()
        and active() == [oldhash]
        and installed() == oldhash,
        "Production changed or still draining",
    )
    require(
        "QA PASSED" in (folder / "qa.log").read_text()
        and image(TAG + sha)["Id"] == staged["image"]
        and digest(binary) == staged["binary"] == image_hash(TAG + sha),
        "QA or image mismatch",
    )
    if not backup.exists():
        with tempfile.TemporaryDirectory(dir=folder) as tmp:
            restore_dir = Path(tmp) / "rollback"
            restore_dir.mkdir()
            shutil.copy2(COMPOSE, restore_dir / "docker-compose.yml")
            run("docker", "cp", "sub2api:/app/sub2api", str(restore_dir / "sub2api"))
            require(
                digest(restore_dir / "sub2api") == oldhash, "Invalid rollback binary"
            )
            restore_dir.rename(backup)
    require(
        digest(prior) == oldhash
        and (backup / "docker-compose.yml").read_bytes()
        == before
        == COMPOSE.read_bytes(),
        "Rollback copy is stale",
    )
    checks = []
    stop = threading.Event()

    def monitor():
        while not stop.is_set():
            checks.append(healthy())
            stop.wait(0.2)

    worker = threading.Thread(target=monitor, daemon=True)
    worker.start()
    try:
        setcompose(after, sha)
        swap(binary, sha, staged["binary"])
        (folder / "rolled-back").unlink(missing_ok=True)
        (folder / "live").write_text(str(time.time()))
    except BaseException:
        restore()
        raise
    finally:
        stop.set()
        worker.join()
        print("probes", len(checks), "unsuccessful", checks.count(False))


if __name__ == "__main__":
    os.umask(0o077)
    require(
        len(sys.argv) == 3
        and sys.argv[1] in ("publish", "rollback")
        and SHA.fullmatch(sys.argv[2]),
        "Usage: publish.py publish|rollback SHA",
    )
    with (DEPLOY / "ovh-release.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        promote(sys.argv[2], sys.argv[1] == "rollback")
