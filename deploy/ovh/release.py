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

import runtime
import retention
import guard

HERE = Path(__file__).resolve().parent
DEPLOY = HERE.parent
MANAGED = DEPLOY / "managed"
TRANSACTION = DEPLOY / "ovh-transaction.json"
COMPOSE = Path("/root/sub2api-deploy/docker-compose.yml")
TAG = f"sub2api:v{runtime.LEGACY_VERSION}-gpt62-"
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


def image_tag(data):
    version = data.get("version", runtime.LEGACY_VERSION)
    require(version in (runtime.LEGACY_VERSION, runtime.BUILD_VERSION), "Unknown release version")
    return f"sub2api:v{version}-gpt62-" + data["sha"]


def compose_tag(config=None):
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
    return json.loads(rendered)["services"]["sub2api"]["image"]


def current(config=None):
    tag = compose_tag(config)
    sha = tag[-9:]
    require(SHA.fullmatch(sha) and any(
        tag == image_tag(dict(sha=sha, version=v))
        for v in (runtime.LEGACY_VERSION, runtime.BUILD_VERSION)
    ), "Unexpected sub2api image")
    return sha


def rollback_compose(backup, old):
    config = backup / "docker-compose.yml"
    before = config.read_bytes()
    require(
        before.count(image_tag(manifest(old)).encode()) == 1
        and compose_tag(config) == image_tag(manifest(old))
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


def check_qa(folder, data):
    log = folder / ("qa-recheck.log" if data.get("recheck") else "qa.log")
    require(not log.is_symlink(), "Invalid QA path")
    lines = log.read_text().splitlines()
    require(
        lines[-3:]
        == ["RELOAD AND RETENTION PASSED", "QA PASSED", "isolated resources removed"]
        and lines.count("QA PASSED") == 1
        and not any("QA FAILED" in line.upper() for line in lines),
        "QA incomplete or contradictory",
    )
    if "qa" in data or "resources" in data:
        require(data.get("qa") == qa_record(log, data), "QA evidence mismatch")


def qa_record(log, data):
    record = dict(
        status="passed",
        sha=data["sha"],
        binary=data["binary"],
        image=data["image"],
        resources=data.get("resources"),
        log_sha256=digest(log),
    )
    if "recheck" in data:
        record["previous"] = data["previous"]
    return record


def verify_artifact(data):
    sha = data["sha"]
    require(
        digest(MANAGED / sha / "sub2api") == data["binary"]
        and image(image_tag(data))["Id"] == data["image"]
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
    if "resources" in data:
        require(
            runtime.live_files() == data["resources"], "Installed resources changed"
        )
    require(
        manifest(sha) == data
        and compose_tag() == image_tag(data)
        and installed() == data["binary"]
        and serving(data["binary"])
        and image(image_tag(data))["Id"] == data["image"]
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


def verify_adoption(data):
    resources = data.get("resources")
    if resources is None:
        resources = runtime.image_files(data["image"])[1]
    require(
        current() == data["sha"]
        and installed() == data["binary"]
        and serving(data["binary"])
        and runtime.live_files() == resources,
        "Adoption baseline changed",
    )


def finish_stage(pending, sha, adopt):
    data = manifest(sha, pending)
    check_qa(pending, data)
    tag = image_tag(data)
    require(
        data["previous"] == current()
        and (sha == data["previous"]) == adopt
        and digest(pending / "sub2api") == data["binary"]
        and image_hash(data["image"]) == data["binary"],
        "Staged build changed or baseline moved",
    )
    existing = image(tag)["Id"] if run("docker", "image", "ls", "-q", tag) else None
    if adopt:
        original = data["original"]
        require(existing in (original, data["image"]), "Adoption tag changed")
        verify_adoption(data)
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
    check_qa(target, data)
    files = {"manifest.json", "qa.log", "sub2api"}
    sha = data["sha"]
    if adopt:
        # The old installer restored the original tag and left a live marker
        # even when tagging failed. Rebuild and QA against that exact baseline.
        files.add("live")
        original = image("sub2api:legacy-" + sha)["Id"]
        require(
            "original" not in data
            and image(image_tag(data))["Id"] == original
            and digest(source) == data["binary"] == installed() == image_hash(original)
            and serving(data["binary"]),
            "Unknown legacy adoption state",
        )
    require(
        data["previous"] == current_sha
        and (sha == current_sha) == adopt
        and {p.name for p in target.iterdir()} == files
        and digest(target / "sub2api") == data["binary"],
        "Cannot rebuild an unrecognized or published release",
    )
    target.rename(MANAGED / (".untagged-" + data["sha"]))
    sync_dir(MANAGED)


def run_qa(sha, tag, inherited):
    report = MANAGED / (sha + ".qa.log")
    with report.open("w") as log:
        sp.run(
            ["python3", "-B", HERE / "qa.py", tag],
            stdout=log,
            pass_fds=inherited,
            stderr=sp.STDOUT,
            check=True,
        )
    return report


def requalify(folder, data, old, inherited):
    # Only reuse the exact immutable build. A divergent branch must merge
    # production first, even if its previous QA run passed.
    sha = data["sha"]
    require(
        sha != old
        and retention.unpublished(folder)
        and not (folder / "expiring").exists()
        and not (folder / "expired-candidate").exists()
        and digest(folder / "sub2api") == data["binary"],
        "Cannot rebase published, retiring or invalid release",
    )
    check_qa(folder, data)
    git = ("git", "--git-dir", DEPLOY / "release.git")
    commit = run(*git, "rev-parse", "--verify", "refs/heads/build-" + sha)
    require(commit.startswith(sha), "Candidate Git reference changed")
    run(*git, "merge-base", "--is-ancestor", old, commit)
    tag = image_tag(data)
    if folder.name == ".staged-" + sha and not run("docker", "image", "ls", "-q", tag):
        tag = "sub2api:ovh-check-" + sha
    require(
        image(tag)["Id"] == data["image"] and image_hash(data["image"]) == data["binary"],
        "Candidate image mismatch",
    )
    resources = runtime.image_files(data["image"])[1]
    require(
        data.get("resources", resources) == resources, "Candidate resources changed"
    )
    require(not (folder / "rollback").is_symlink(), "Invalid candidate backup")
    report = run_qa(sha, tag, inherited)
    require(
        current() == old
        and image(tag)["Id"] == data["image"]
        and manifest(sha, folder) == data,
        "Candidate or production changed during QA",
    )
    # Alternate log slots. Until the manifest rename, the previous QA proof
    # remains valid even if power is lost while writing the new evidence.
    updated = dict(
        data, previous=old, resources=resources, recheck=not data.get("recheck")
    )
    log = folder / ("qa-recheck.log" if updated["recheck"] else "qa.log")
    atomic_write(log, report.read_bytes())
    updated["qa"] = qa_record(log, updated)
    check_qa(folder, updated)
    backup = folder / "rollback"
    if backup.exists():
        # A never-live candidate can have a backup from an aborted publish.
        # The next publish must take a fresh copy of the new baseline.
        with tempfile.TemporaryDirectory(dir=MANAGED) as tmp:
            backup.rename(Path(tmp) / "rollback")
            sync_dir(folder)
    (folder / "rolled-back").unlink(missing_ok=True)
    atomic_write(folder / "manifest.json", json.dumps(updated).encode())
    report.unlink()
    print("Requalified", sha, "against", old)


def stage(sha, source, adopt, lock=None):
    inherited = (lock.fileno(),) if lock else ()
    old = current()
    target = MANAGED / sha
    version = runtime.LEGACY_VERSION if adopt else runtime.BUILD_VERSION
    tag = image_tag(dict(sha=sha, version=version))
    pending = MANAGED / (".staged-" + sha)
    candidate = "sub2api:ovh-check-" + sha
    if pending.exists():
        require(not target.exists(), "Conflicting release directories")
        data = manifest(sha, pending)
        if not adopt and data["previous"] != old:
            requalify(pending, data, old, inherited)
        finish_stage(pending, sha, adopt)
        if (
            run("docker", "image", "ls", "-q", candidate)
            and image(candidate)["Id"] == manifest(sha)["image"]
        ):
            run("docker", "image", "rm", candidate)
        print("Resumed", sha)
        return
    if (target / "retired").is_file() and (target / "expired-candidate").is_file():
        archived = MANAGED / (".archive-" + sha + "-" + str(time.time_ns()))
        tag = image_tag(manifest(sha))
        require(
            not (target / "live").exists()
            and not (target / "rollback/sub2api").exists()
            and sha != old
            and not run("docker", "image", "ls", "-q", tag),
            "Unexpected retired candidate",
        )
        target.rename(archived)
        sync_dir(MANAGED)
    if target.exists():
        data = manifest(sha)
        tag = image_tag(data)
        require(
            (data["previous"] == sha) == adopt
            and not (target / "retired").exists()
            and not (target / "expiring").exists(),
            "Invalid existing release",
        )
        if not adopt and data["previous"] != old:
            requalify(target, data, old, inherited)
            return
        if (adopt and image(tag)["Id"] != data["image"]) or (
            not adopt and not run("docker", "image", "ls", "-q", tag)
        ):
            source = source.resolve(strict=True)
            require(not source.is_relative_to(target), "Use a separate build input")
            isolate_legacy_orphan(target, data, old, adopt, source)
        else:
            verify_artifact(data)
            check_qa(target, data)
            if adopt:
                verify_adoption(data)
            print("Already verified", sha)
            return
    require((old == sha) == adopt, "Only adopt can repackage the current release")
    source = source.resolve(strict=True)
    if not adopt:
        require(
            not run("docker", "image", "ls", "-q", tag), "Release tag already exists"
        )
    base = image(BASE)
    require(base["Id"] == BASE_ID, "Unexpected runtime image")
    with tempfile.TemporaryDirectory(prefix=".build-", dir=MANAGED) as tmp:
        work = Path(tmp)
        (work / ".ovh-build").write_text(work.name)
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
                ["bash", HERE / "build.sh", source, sha, old, DEPLOY / "release.git", version],
                cwd=work,
                pass_fds=inherited,
                check=True,
            )
            (work / "sub2api").rename(binary)
        checksum = digest(binary)
        output = sp.check_output([binary, "--version"], stderr=sp.STDOUT, text=True)
        runtime.check_version(output, sha, version)
        require(
            run(binary, "-graceful-check") == "sub2api-graceful-v1",
            "Missing graceful reload support",
        )
        try:
            resources = runtime.build(
                BASE_ID, binary, None if adopt else work / "src", candidate
            )
            built = image(candidate)
            require(runtime.compatible(image(BASE_ID), built), "Runtime config changed")
            layers = built["RootFS"]["Layers"]
            require(
                layers[:-1] == base["RootFS"]["Layers"],
                "Unexpected additional layers",
            )
            require(image_hash(candidate) == checksum, "Incorrect image executable")
            if adopt:
                original = image(tag)
                require(
                    runtime.compatible(original, built)
                    and runtime.filesystem(original["Id"])
                    == runtime.filesystem(built["Id"])
                    and original["RootFS"]["Layers"][: len(layers) - 1] == layers[:-1],
                    "Runtime configuration changed",
                )
            report = run_qa(sha, candidate, inherited)
            shutil.copyfile(report, result / "qa.log")
            require(current() == old, "Production changed during QA")
            metadata = dict(
                sha=sha,
                previous=old,
                version=version,
                binary=checksum,
                image=built["Id"],
                resources=resources,
            )
            metadata["qa"] = qa_record(result / "qa.log", metadata)
            check_qa(result, metadata)
            if adopt:
                metadata["original"] = original["Id"]
                (result / "live").write_text(str(time.time()))
            for path in result.iterdir():
                with path.open("r+b") as stream:
                    os.fsync(stream.fileno())
            atomic_write(result / "manifest.json", json.dumps(metadata).encode())
            result.rename(pending)
            sync_dir(MANAGED)
            report.unlink()
            finish_stage(pending, sha, adopt)
            print("Verified", sha, len(layers), "layers", built["Size"], "bytes")
        finally:
            # Preserve the verified image by tag across failures and retries.
            if not pending.exists() and run("docker", "image", "ls", "-q", candidate):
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
        parent = MANAGED / old
        if (parent / "retired").is_file():
            # After a rollback the oldest retained parent can be fewer than
            # two steps away. Missing metadata alone is never a boundary.
            require(
                not (parent / "live").exists()
                and not (parent / "expired-candidate").exists()
                and not (parent / "retired").is_symlink()
                and not (parent / "sub2api").exists(),
                "Invalid retired rollback boundary",
            )
            break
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
    unused = retention.candidates(MANAGED, keep)
    for sha in expired(history, live) + unused:
        if sha in keep:
            continue
        record = manifest(sha)
        path = MANAGED / sha
        files = [path / "sub2api", path / "rollback/sub2api"]
        require(all(f.resolve() == f for f in files), "Symlink in managed path")
        tag = image_tag(record)
        if run("docker", "image", "ls", "-q", tag):
            require(image(tag)["Id"] == record["image"], "Unexpected image ID")
            if run("docker", "ps", "-aq", "--filter", "ancestor=" + tag):
                continue
        if sha in unused and files[0].exists():
            require(digest(files[0]) == record["binary"], "Unrecognized candidate")
        plan.append((record, files))
    print(
        "Verified",
        live,
        "protected",
        sorted(keep),
        "retire",
        [x["sha"] for x, _ in plan],
    )
    print(
        "Candidate expiry",
        unused,
        "local bytes",
        sum(f.stat().st_size for _, files in plan for f in files if f.exists()),
    )
    if dry_run:
        return live
    for record, files in plan:
        verify_live(data, compose)
        sha = record["sha"]
        tag = image_tag(record)
        require(not TRANSACTION.exists() and manifest(sha) == record, "Release changed")
        path = MANAGED / sha
        if sha in unused:
            require(
                not (path / "live").exists() and retention.unpublished(path),
                "Candidate became active",
            )
            atomic_write(path / "expiring", str(time.time()).encode())
        if run("docker", "image", "ls", "-q", tag):
            require(image(tag)["Id"] == record["image"], "Image tag changed")
            if run("docker", "ps", "-aq", "--filter", "ancestor=" + tag):
                continue
            run("docker", "image", "rm", tag)
        for file in files:
            file.unlink(missing_ok=True)
        if sha in unused:
            atomic_write(path / "expired-candidate", b"1")
            (path / "expiring").rename(path / "retired")
        else:
            (path / "live").rename(path / "retired")
            (path / "retired").touch()
        print("Retired", sha)
    return live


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
            if args.dry_run:
                live = cleanup(True)
                retention.clean_extras(MANAGED, live, True, run, image)
            else:
                with guard.operation():
                    live = cleanup()
                    retention.clean_extras(MANAGED, live, False, run, image)
        else:
            require(not TRANSACTION.exists(), "Run release recover first")
            require(SHA.fullmatch(args.sha), "Expected nine lower-case hex digits")
            if args.command == "adopt":
                with guard.operation():
                    stage(args.sha, args.source, True, lock)
            else:
                stage(args.sha, args.source, False, lock)


if __name__ == "__main__":
    main()
