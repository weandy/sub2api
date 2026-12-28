"""Build one runtime layer without accumulating shared builder cache."""

from contextlib import contextmanager
import hashlib
import os
from contextlib import ExitStack
import re
import subprocess as sp
import sys
import tarfile
import tempfile
import uuid

FILES = (
    "model-pricing/README.md",
    "model-pricing/model_prices_and_context_window.json",
)
ENTRY = "/app/docker-entrypoint.sh"


LEGACY_VERSION = "0.2.32"
BUILD_VERSION = "0.2.33"


def check_version(output, sha, version=None):
    # swap.sh handles both the new release and a rollback. Staging passes
    # the exact source version in addition to checking the commit.
    allowed = (LEGACY_VERSION, BUILD_VERSION)
    if version is not None and version not in allowed:
        raise ValueError("Unsupported release version")
    expected = {
        f"Sub2API {v}-gpt62 (commit: {sha}-gpt62, built: "
        for v in allowed if version is None or version == v
    }
    if not re.fullmatch("[a-f0-9]{9}", sha):
        raise ValueError("Invalid commit")
    matches = re.findall(r"Sub2API [^\s]+ \(commit: [^,]+, built: ", output)
    if len(matches) != 1 or matches[0] not in expected:
        raise ValueError("Unexpected version or commit")


@contextmanager
def container(image):
    cid = sp.check_output(
        [
            "docker",
            "create",
            "--pull=never",
            "--network=none",
            "--name",
            "ovh-scratch-" + uuid.uuid4().hex,
            image,
        ],
        text=True,
    ).strip()
    try:
        yield cid
    finally:
        sp.run(["docker", "rm", cid], check=True, stdout=sp.DEVNULL)


def filesystem(image):
    # Compare the complete merged rootfs, including whiteouts, rather than
    # trusting only layer prefixes. Docker injects three host-specific files.
    items = {}
    with (
        container(image) as cid,
        sp.Popen(["docker", "export", cid], stdout=sp.PIPE) as proc,
    ):
        with tarfile.open(fileobj=proc.stdout, mode="r|") as archive:
            for item in archive:
                if item.name in (
                    "app/sub2api",
                    "etc/hostname",
                    "etc/hosts",
                    "etc/resolv.conf",
                ):
                    continue
                checksum = None
                if item.isfile():
                    checksum = hashlib.file_digest(
                        archive.extractfile(item), "sha256"
                    ).hexdigest()
                items[item.name] = (
                    item.type,
                    item.mode,
                    item.uid,
                    item.gid,
                    item.linkname,
                    checksum,
                )
        proc.stdout.read()
        if proc.wait():
            raise RuntimeError("Image export failed")
    return items


def compatible(original, built):
    def config(image):
        # ArgsEscaped is a Windows command-line flag omitted by Linux commits.
        return {k: v for k, v in image["Config"].items() if k != "ArgsEscaped"}

    return (
        original["Os"] == built["Os"] == "linux"
        and original["Architecture"] == built["Architecture"]
        and config(original) == config(built)
        and not config(original).get("Volumes")
    )


def file_map(root):
    paths = list(root.rglob("*"))
    if any(path.is_symlink() for path in paths) or {
        path.relative_to(root).as_posix() for path in paths if path.is_file()
    } != set(FILES):
        raise RuntimeError("Resource layout changed; review the runtime image")
    return {
        name: hashlib.sha256((root / name).read_bytes()).hexdigest() for name in FILES
    }


def image_files(image):
    output = sp.check_output(
        [
            "docker",
            "run",
            "--network=none",
            "--rm",
            "--pull=never",
            "--entrypoint",
            "sh",
            image,
            "-ec",
            "sha256sum /app/docker-entrypoint.sh; find /app/resources -type f -exec sha256sum {} +",
        ],
        text=True,
    )
    entries = dict(
        (line.split(maxsplit=1)[1], line.split()[0]) for line in output.splitlines()
    )
    entry = entries.pop(ENTRY)
    if set(entries) != {"/app/resources/" + name for name in FILES}:
        raise RuntimeError("Unexpected runtime files")
    return entry, {name: entries["/app/resources/" + name] for name in FILES}


def build(base, binary, source, candidate):
    entry, resources = image_files(base)
    files = {"sub2api": binary}
    if source:
        if (
            hashlib.sha256(
                (source / "deploy/docker-entrypoint.sh").read_bytes()
            ).hexdigest()
            != entry
        ):
            raise RuntimeError("Entrypoint changed; refresh pinned base first")
        root = source / "backend/resources"
        resources = file_map(root)
        files.update({"resources/" + name: root / name for name in FILES})
    with container(base) as cid, tempfile.TemporaryFile() as stream:
        with tarfile.open(fileobj=stream, mode="w") as archive:
            for name, path in files.items():
                info = archive.gettarinfo(str(path), arcname=name)
                info.uid = info.gid = 1000
                info.uname = info.gname = ""
                info.mode = 0o755 if name == "sub2api" else 0o644
                with path.open("rb") as fp:
                    archive.addfile(info, fp)
        stream.seek(0)
        sp.run(["docker", "cp", "-a", "-", cid + ":/app/"], stdin=stream, check=True)
        ident = sp.check_output(["docker", "commit", cid, candidate], text=True).strip()
    if image_files(ident) != (entry, resources):
        raise RuntimeError("Image resources differ from source")
    return resources


def live_files():
    result = sp.check_output(
        [
            "docker",
            "exec",
            "sub2api",
            "sha256sum",
            *["/app/resources/" + name for name in FILES],
        ],
        text=True,
    )
    return {
        line.split()[1].removeprefix("/app/resources/"): line.split()[0]
        for line in result.splitlines()
    }


def install_resource(name, body):
    # Keep the rename in the flock owner. A detached Docker exec could otherwise
    # finish an old write after a crash and a successful recovery.
    if name not in FILES:
        raise ValueError("Unknown resource")
    pid = sp.check_output(
        ["docker", "inspect", "-f", "{{.State.Pid}}", "sub2api"], text=True
    ).strip()
    if not pid.isdecimal() or int(pid) <= 1:
        raise RuntimeError("No running application")
    parts = name.split("/")
    with ExitStack() as stack:
        directory = os.open(f"/proc/{pid}/root", os.O_RDONLY | os.O_DIRECTORY)
        stack.callback(os.close, directory)
        for component in ["app", "resources", *parts[:-1]]:
            directory = os.open(
                component,
                os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW,
                dir_fd=directory,
            )
            stack.callback(os.close, directory)
        temporary = ".ovh-" + uuid.uuid4().hex
        fd = os.open(
            temporary, os.O_CREAT | os.O_WRONLY | os.O_EXCL, 0o600, dir_fd=directory
        )
        try:
            with os.fdopen(fd, "wb") as stream:
                stream.write(body)
                stream.flush()
                os.fchown(fd, 1000, 1000)
                os.fchmod(fd, 0o644)
                os.fsync(fd)
            os.replace(temporary, parts[-1], src_dir_fd=directory, dst_dir_fd=directory)
            os.fsync(directory)
        except BaseException:
            try:
                os.unlink(temporary, dir_fd=directory)
            except FileNotFoundError:
                pass
            raise


def sync_resources(data):
    """Replace only known files, by rename. Recovery repeats this from the old image."""
    expected = data.get("resources")
    if expected is None:
        expected = image_files(data["image"])[1]
    actual = live_files()
    for name in FILES:
        if actual[name] == expected[name]:
            continue
        dest = "/app/resources/" + name
        body = sp.check_output(
            [
                "docker",
                "run",
                "--rm",
                "--network=none",
                "--pull=never",
                "--entrypoint",
                "cat",
                data["image"],
                dest,
            ]
        )
        if hashlib.sha256(body).hexdigest() != expected[name]:
            raise RuntimeError("Resource digest mismatch")
        install_resource(name, body)
    if live_files() != expected:
        raise RuntimeError("Resource installation failed")


if __name__ == "__main__":
    check_version(sys.stdin.read(), sys.argv[1])
