"""Housekeeping limited to artifacts owned by the OVH toolchain."""

from datetime import datetime
import os
from pathlib import Path
import re
import shutil
import subprocess as sp
import sys
import time

DAY = 86400
SHA = re.compile("[a-f0-9]{9}")


def unpublished(folder):
    if any((folder / n).exists() for n in ("live", "retired")):
        return False
    backup = folder / "rollback"
    if backup.exists() and (
        backup.is_symlink()
        or not backup.is_dir()
        or not {f.name for f in backup.iterdir()} <= {"sub2api", "docker-compose.yml"}
    ):
        return False
    names = {p.name for p in folder.iterdir()}
    return names <= {
        "rollback",
        "rolled-back",
        "manifest.json",
        "sub2api",
        "qa.log",
        "qa-recheck.log",
        "expiring",
        "expired-candidate",
    } and ({"manifest.json", "sub2api", "qa.log"} <= names or "expiring" in names)


def candidates(managed, protected):
    pending = []
    interrupted = []
    for folder in managed.iterdir():
        if not SHA.fullmatch(folder.name) or folder.name in protected:
            continue
        if folder.is_symlink() or not folder.is_dir():
            continue
        if not unpublished(folder):
            continue
        if (managed / (".staged-" + folder.name)).exists():
            continue
        if (folder / "expiring").is_file():
            interrupted.append(folder.name)
        else:
            pending.append((folder.stat().st_mtime, folder.name))
    cutoff = time.time() - 3 * DAY
    return interrupted + [sha for ts, sha in sorted(pending)[:-2] if ts < cutoff]


def stale(path, days):
    return not path.is_symlink() and path.stat().st_mtime < time.time() - days * DAY


def clean_extras(managed, live, dry_run, run, image):
    seed = managed.parent / "release.git"
    git = ["git", "--git-dir=" + str(seed)]
    for path in managed.iterdir():
        if path.is_symlink():
            continue
        if (
            re.fullmatch(r"\.build-[a-z0-9_]{8}", path.name)
            and path.is_dir()
            and stale(path, 1)
        ):
            if (path / ".ovh-build").is_file() and (
                path / ".ovh-build"
            ).read_text() == path.name:
                print("Stale workspace", path.name)
                if not dry_run:
                    shutil.rmtree(path)
        elif (
            re.fullmatch(r"[0-9a-f]{9}\.qa\.log", path.name)
            and path.is_file()
            and stale(path, 30)
        ):
            print("Expired QA log", path.name)
            if not dry_run:
                path.unlink()
        elif (
            SHA.fullmatch(path.name)
            and (path / "retired").is_file()
            and stale(path / "retired", 30)
        ):
            for report in (path / "qa.log", path / "qa-recheck.log"):
                if report.is_file() and not report.is_symlink():
                    print("Archived QA log", path.name)
                    if not dry_run:
                        report.unlink()
    # Only drop redundant build refs reachable from a retained live commit.
    if seed.is_dir():
        for line in run(
            *git,
            "for-each-ref",
            "--merged=" + live,
            "--format=%(refname) %(objectname)",
            "refs/heads/build-*",
        ).splitlines():
            ref, oid = line.split()
            sha = ref.removeprefix("refs/heads/build-")
            folder = managed / sha
            if (
                not SHA.fullmatch(sha)
                or not oid.startswith(sha)
                or sha == live
                or folder.is_symlink()
            ):
                continue
            if not (folder / "retired").is_file():
                continue
            print("Redundant Git ref", ref)
            if not dry_run:
                run(*git, "update-ref", "-d", ref, oid)
    for tag in run(
        "docker", "image", "ls", "--format", "{{.Tag}}", "sub2api"
    ).splitlines():
        if not re.fullmatch("ovh-check-[0-9a-f]{9}", tag):
            continue
        sha = tag[-9:]
        if sha == live or (managed / (".staged-" + sha)).exists():
            continue
        name = "sub2api:" + tag
        meta = image(name)
        if datetime.fromisoformat(meta["Created"]).timestamp() > time.time() - DAY:
            continue
        if run("docker", "ps", "-aq", "--filter", "ancestor=" + meta["Id"]):
            continue
        print("Expired QA tag", name)
        if not dry_run and image(name)["Id"] == meta["Id"]:
            run("docker", "image", "rm", name)
    for line in run(
        "docker", "ps", "-a", "--filter", "status=created", "--format", "{{.Names}}"
    ).splitlines():
        if not re.fullmatch("ovh-scratch-[0-9a-f]{32}", line):
            continue
        created = run("docker", "inspect", "-f", "{{.Created}}", line)
        if datetime.fromisoformat(created).timestamp() < time.time() - DAY:
            print("Expired scratch container", line)
            if not dry_run:
                run("docker", "rm", line)


def unused(path):
    # Keep an open descriptor as a positive control. Even an unused file
    # must be reported by fuser with exactly our own PID and no diagnostics.
    with path.open("rb") as stream:
        stat = os.fstat(stream.fileno())
        if stat.st_nlink != 1 or stream.read(4) != b"\x7fELF":
            return False
        result = sp.run(
            ["fuser", str(path)], capture_output=True, text=True, timeout=10
        )
        return (
            result.returncode == 0
            and result.stdout.split() == [str(os.getpid())]
            and result.stderr.strip() == str(path) + ":"
            and os.path.samestat(stat, path.lstat())
        )


def tests(root):
    if not shutil.which("fuser") or not root.is_dir() or root.is_symlink():
        raise RuntimeError("Missing test workspace or fuser")
    for pattern in ("*.test", "*/*.test"):
        for path in root.glob(pattern):
            if (
                path.resolve() == path
                and path.is_file()
                and stale(path, 1)
                and root.stat().st_dev == path.stat().st_dev
                and unused(path)
            ):
                path.unlink()


if __name__ == "__main__":
    tests(Path(sys.argv[1]))
