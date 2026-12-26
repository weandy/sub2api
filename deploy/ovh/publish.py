#!/usr/bin/python3
"""Promote verified releases. Unfinished transactions recover to their baseline."""

import fcntl
import hashlib
import json
import os
from pathlib import Path
import subprocess as sp
import sys
import tempfile
import threading
import time

import guard
import runtime

from release import (
    COMPOSE,
    DEPLOY,
    MANAGED,
    SHA,
    TAG,
    TRANSACTION,
    atomic_write,
    boot_id,
    check_qa,
    current,
    digest,
    installed,
    manifest,
    require,
    rollback_compose,
    run,
    serving,
    sync_dir,
    verify_artifact,
    verify_live,
)


def setcompose(content, expected, sha):
    if content != expected:
        atomic_write(COMPOSE, content, expected=expected)
    require(
        current() == sha and COMPOSE.read_bytes() == content,
        "Compose validation failed",
    )


def swap(binary, sha, lock):
    # A parent killed during the swap must not release the lock under the shell.
    sp.run(
        ["bash", DEPLOY / "swap.sh", "sub2api", binary, sha, "8080"],
        check=True,
        pass_fds=(lock.fileno(),),
        env=dict(os.environ, OVH_LOCK_FD=str(lock.fileno())),
    )


def prepare_backup(folder, old, before):
    backup = folder / "rollback"
    if not backup.exists():
        with tempfile.TemporaryDirectory(dir=folder) as tmp:
            restore_dir = Path(tmp) / "rollback"
            restore_dir.mkdir()
            atomic_write(restore_dir / "docker-compose.yml", before)
            binary = restore_dir / "sub2api"
            run("docker", "cp", "sub2api:/app/sub2api", str(binary))
            require(digest(binary) == old["binary"], "Invalid rollback binary")
            with binary.open("r+b") as stream:
                os.fsync(stream.fileno())
            sync_dir(restore_dir)
            restore_dir.rename(backup)
            sync_dir(folder)
    require(
        (backup / "docker-compose.yml").read_bytes() == before
        and digest(backup / "sub2api") == old["binary"],
        "Stale rollback copy",
    )


def baseline(folder, staged, old):
    before = rollback_compose(folder / "rollback", old["sha"])
    tag = (TAG + old["sha"]).encode()
    return before, before.replace(tag, (TAG + staged["sha"]).encode())


def transaction(staged, old, before):
    return dict(target=staged, baseline=old, compose=hashlib.sha256(before).hexdigest())


def begin(record, operation):
    require(not TRANSACTION.exists(), "Run release recover first")
    atomic_write(TRANSACTION, json.dumps(dict(record, operation=operation)).encode())


def finish(folder, marker):
    atomic_write(folder / marker, str(time.time()).encode())
    if marker == "live":
        (folder / "rolled-back").unlink(missing_ok=True)
        sync_dir(folder)
    TRANSACTION.unlink()
    sync_dir(TRANSACTION.parent)


def recover(lock):
    if not TRANSACTION.exists():
        print("No pending transaction")
        return
    record = json.loads(TRANSACTION.read_text())
    staged = manifest(record["target"]["sha"])
    old = manifest(staged["previous"])
    folder = MANAGED / staged["sha"]
    before, after = baseline(folder, staged, old)
    operation = record.pop("operation")
    require(
        operation in ("publish", "rollback")
        and record == transaction(staged, old, before),
        "Transaction metadata changed",
    )
    restore(folder, staged, old, before, after, lock)


def restore(folder, staged, old, before, after, lock):
    verify_artifact(old)
    prior = folder / "rollback/sub2api"
    observed = COMPOSE.read_bytes()
    require(
        digest(prior) == old["binary"]
        and observed in (before, after)
        and installed() in (old["binary"], staged["binary"]),
        "Rollback baseline mismatch; transaction retained",
    )
    setcompose(before, observed, old["sha"])
    runtime.sync_resources(old)
    # A still-draining old worker or a late READY must never certify recovery.
    if installed() != old["binary"] or not serving(old["binary"]):
        swap(prior, old["sha"], lock)
    verify_live(old, before)
    finish(folder, "rolled-back")
    print("Restored", old["sha"])


def probes_ok(checks):
    failures = 0
    for ok in checks:
        failures = 0 if ok else failures + 1
        if failures >= 3:
            return False
    return bool(checks)


def promote(sha, manual, lock):
    require(not TRANSACTION.exists(), "Run release recover first")
    folder = MANAGED / sha
    staged = manifest(sha)
    require(staged["previous"] != sha, "Use the adoption rollback procedure")
    old = manifest(staged["previous"])
    require((MANAGED / old["sha"] / "live").is_file(), "Missing previous live release")
    if not manual:
        require(
            not (folder / "expiring").exists() and not (folder / "retired").exists(),
            "Release retired",
        )
        initial = COMPOSE.read_bytes()
        verify_live(old, initial)
        verify_artifact(staged)
        check_qa(folder, staged)
        prepare_backup(folder, old, initial)
    before, after = baseline(folder, staged, old)
    record = transaction(staged, old, before)
    if manual:
        verify_artifact(old)
        require(
            COMPOSE.read_bytes() in (before, after)
            and digest(folder / "rollback/sub2api") == old["binary"]
            and installed() in (old["binary"], staged["binary"]),
            "Wrong rollback target",
        )
        begin(record, "rollback")
        restore(folder, staged, old, before, after, lock)
        return

    checks = []
    stop = threading.Event()

    def monitor():
        while not stop.is_set():
            checks.append(bool(boot_id()))
            stop.wait(0.2)

    worker = threading.Thread(target=monitor, daemon=True)
    worker.start()
    try:
        begin(record, "publish")
        try:
            setcompose(after, before, sha)
            runtime.sync_resources(staged)
            swap(folder / "sub2api", sha, lock)
            verify_artifact(old)
            require(manifest(old["sha"]) == old, "Rollback metadata changed")
            verify_live(staged, after)
            stop.set()
            worker.join()
            require(probes_ok(checks), "Three consecutive health probes failed")
        except BaseException:
            recover(lock)
            raise
        finish(folder, "live")
        print("Published", sha)
    finally:
        stop.set()
        worker.join()
        print("probes", len(checks), "unsuccessful", checks.count(False))


if __name__ == "__main__":
    os.umask(0o077)
    with (DEPLOY / "ovh-release.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        with guard.operation() as owner:
            os.environ["OVH_OPERATION"] = owner
            if sys.argv[1:] == ["recover"]:
                recover(lock)
            else:
                require(
                    len(sys.argv) == 3
                    and sys.argv[1] in ("publish", "rollback")
                    and SHA.fullmatch(sys.argv[2]),
                    "Usage: release publish|rollback SHA or release recover",
                )
                promote(sys.argv[2], sys.argv[1] == "rollback", lock)
