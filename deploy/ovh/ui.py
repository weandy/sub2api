"""Build the OVH UI locally and validate every file before Go embedding."""

import argparse
import hashlib
from html.parser import HTMLParser
import json
from pathlib import Path
import re
import subprocess as sp
import tarfile
import tempfile


def check(condition, message):
    if not condition:
        raise ValueError(message)


def inventory(root):
    return {
        path.relative_to(root).as_posix(): hashlib.sha256(path.read_bytes()).hexdigest()
        for path in root.rglob("*")
        if path.is_file() and path != root / "ovh-ui.json"
    }


class Entry(HTMLParser):
    def __init__(self):
        super().__init__()
        self.paths = set()

    def handle_starttag(self, tag, attrs):
        fields = dict(attrs)
        if tag == "script" and "src" in fields:
            self.paths.add(fields["src"].lstrip("/"))
        if tag == "link" and fields.get("rel") in ("stylesheet", "modulepreload"):
            self.paths.add(fields["href"].lstrip("/"))


def validate(root, commit):
    record = json.loads((root / "ovh-ui.json").read_bytes())
    check(
        re.fullmatch("[a-f0-9]{40}", commit) and record["commit"] == commit,
        "Wrong UI commit",
    )
    files = inventory(root)
    check(record["files"] == files, "UI files changed")
    graph = json.loads((root / ".vite/manifest.json").read_bytes())
    entry = Entry()
    entry.feed((root / "index.html").read_text(encoding="utf-8"))
    check(
        graph["index.html"]["file"] in entry.paths and entry.paths <= files.keys(),
        "Broken HTML entry",
    )
    for node in graph.values():
        for path in [node["file"], *node.get("css", []), *node.get("assets", [])]:
            check(
                path in files and (root / path).stat().st_size,
                f"Missing UI asset {path}",
            )
        for key in node.get("imports", []) + node.get("dynamicImports", []):
            check(key in graph, f"Missing UI chunk {key}")


def unpack(archive, root, commit):
    root.mkdir(parents=True, exist_ok=True)
    check(not any(root.iterdir()), "Expected empty UI destination")
    with tarfile.open(archive, "r:gz") as bundle:
        for item in bundle:
            check(
                item.isfile()
                and "\\" not in item.name
                and not item.name.startswith("/")
                and ".." not in item.name.split("/"),
                "Invalid UI member",
            )
            path = root / item.name
            path.parent.mkdir(parents=True, exist_ok=True)
            with path.open("xb") as out:
                out.write(bundle.extractfile(item).read())
    validate(root, commit)
    (root / "ovh-ui.json").unlink()
    (root / ".vite/manifest.json").unlink()


def pack(archive):
    frontend = Path(__file__).resolve().parents[2] / "frontend"

    def head():
        check(
            not sp.check_output(
                ["git", "status", "--porcelain", "--untracked-files=all", "--", "."],
                cwd=frontend,
            ),
            "Commit frontend changes before packaging",
        )
        return sp.check_output(
            ["git", "rev-parse", "HEAD"], cwd=frontend, text=True
        ).strip()

    commit = head()
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp) / "dist"
        sp.run(
            [
                "node",
                "node_modules/vite/bin/vite.js",
                "build",
                "--manifest",
                "--outDir",
                root,
            ],
            cwd=frontend,
            check=True,
        )
        check(commit == head(), "HEAD or UI changed during build")
        record = dict(commit=commit, files=inventory(root))
        (root / "ovh-ui.json").write_text(json.dumps(record), encoding="utf-8")
        validate(root, commit)
        archive.parent.mkdir(parents=True, exist_ok=True)
        with tarfile.open(archive, "x:gz") as bundle:
            for path in root.rglob("*"):
                if path.is_file():
                    bundle.add(path, arcname=path.relative_to(root))
    print("UI", commit, len(record["files"]), "files")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("archive", type=Path)
    parser.add_argument("--unpack", type=Path)
    parser.add_argument("--commit")
    args = parser.parse_args()
    if args.unpack:
        unpack(args.archive, args.unpack, args.commit)
    else:
        pack(args.archive)
