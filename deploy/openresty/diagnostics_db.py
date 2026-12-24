"""Publish a seven-day, payload-free Responses database for the local ops API."""
import argparse
import hashlib
import hmac
import json
import os
import re
import secrets
import sqlite3
import tempfile
from collections import Counter
from contextlib import closing
from datetime import datetime, timedelta, timezone
from pathlib import Path

from upload_summary import LARGE, ROUTES, once, records

SIZES = {"unknown", "0", "0-1MB", "1-5MB", "5-10MB", *LARGE}
CATEGORIES = ("instructions", "text", "inline_image", "inline_file", "reference",
              "tool_schema", "tool_call", "tool_result", "reasoning", "other")
SHAPE_SIZES = {"0", "0-1KB", "1-16KB", "16-256KB", "256KB-1MB", *SIZES}
SCHEMA = """
CREATE TABLE metadata (start INTEGER, until INTEGER, salt BLOB, parse_errors INTEGER);
CREATE TABLE traffic (at INTEGER, size TEXT, requests INTEGER, PRIMARY KEY(at,size));
CREATE TABLE large (at INTEGER, edge TEXT, status INTEGER, user_tag BLOB, account_tag BLOB,
                    data TEXT);
CREATE INDEX by_time ON large(at);
"""


def tag(salt, kind, value):
    if type(value) is int and value > 0:
        return hmac.digest(salt, f"{kind}:{value}".encode(), hashlib.sha256)


def metrics(diag):
    # Positive list only. Never copy dynamic keys, payloads or upstream errors.
    p = diag.get("body_progress", {})
    durations = diag.get("durations_ms", {})
    offsets = diag.get("offsets_ms", {})
    out = {key: durations.get(key) for key in (
        "body_read", "body_1mb", "body_5mb", "body_10mb", "body_15mb", "body_20mb",
        "auth", "body_decode", "body_parse", "security_audit", "scheduler", "user_wait", "account_wait")}
    out.update({key: p.get(key) for key in (
        "body_max_gap_ms", "body_stall_1s_count", "body_stall_5s_count",
        "body_stall_10s_count", "tail_wait_ms", "body_completion_ratio", "complete")})
    out["output"] = min((offsets[key] for key in ("first_text", "first_tool") if key in offsets), default=None)
    out["sends"] = diag.get("sends", 0)
    if out["sends"] == 1 and len(diag.get("attempts", [])) == 1:
        attempt = diag["attempts"][0]
        out.update(write=attempt.get("write_ms"), wait_header=attempt.get("wait_header_ms"))
    out = {k: v for k, v in out.items() if
           (k == "complete" and type(v) is bool) or
           (k == "body_completion_ratio" and type(v) in (int, float) and 0 <= v <= 1) or
           (k not in ("complete", "body_completion_ratio") and type(v) is int and 0 <= v < 2**63)}
    if diag.get("shape_status") == "ok":
        shape = diag.get("shape", {})
        out["shape"] = {k: shape[k]["bytes"] for k in CATEGORIES
                        if k in shape and shape[k].get("bytes") in SHAPE_SIZES}
    return json.dumps(out, separators=(",", ":"), allow_nan=False)


def build(db, app_events, edge_events, salt, cutoff):
    users, accounts, diagnostics = {}, {}, {}
    for event in app_events:
        if event.get("path") in ROUTES and event.get("method") == "POST":
            key = event.get("request_id")
            if event.get("stage") == "http":
                once(users, key, tag(salt, "user", event.get("user_id")))
            if event.get("component") == "http.access" and "errors" not in event:
                once(accounts, key, tag(salt, "account", event.get("account_id")))
        diag = event.get("diagnostics")
        if isinstance(diag, dict) and any(diag.get(k) in LARGE for k in ("declared_size", "wire_size", "decoded_size")):
            once(diagnostics, event.get("join_id"), (event["_at"], metrics(diag)))

    traffic, joins = Counter(), Counter()
    pending = []
    for event in edge_events:
        key = event.get("join_id")
        size = event.get("content_length")
        if size not in SIZES:
            size = "unknown"
        status = event["status"]
        at = event["_at"]
        if at >= cutoff:
            traffic[at, size] += 1
        if key:
            joins[key] += 1
        if size in LARGE or key in diagnostics:
            node = event.get("edge") or ""
            pending.append((key, at, node if re.fullmatch("[A-Z]{3}", node) else "", status, size in LARGE))

    db.executemany("INSERT INTO traffic VALUES (?,?,?)",
                   ((at, size, n) for (at, size), n in traffic.items()))
    for key, at, edge, status, declared in pending:
        matched = diagnostics.pop(key, None) if joins[key] == 1 else None
        if at < cutoff or (not declared and not matched):
            continue
        db.execute("INSERT INTO large VALUES (?,?,?,?,?,?)", (
            at, edge, status, users.get(key) if matched else None,
            accounts.get(key) if matched else None, matched[1] if matched else None))
    # Without a unique ingress match, count the observation separately. It may
    # describe an already-counted 499. Never assign it to an ingress by time.
    for entry in diagnostics.values():
        if entry and entry[0] >= cutoff:
            db.execute("INSERT INTO large VALUES (?,NULL,NULL,NULL,NULL,?)", entry)
    return sum(traffic.values())


def carry_history(db, output, start, end):
    # Re-read the most recent hour for late access/diagnostic pairs. Copy only
    # retained rows into a fresh file so expired data never lives in free pages.
    if not output.exists():
        return start, start, secrets.token_bytes(32)
    with closing(sqlite3.connect(output.resolve().as_uri() + "?mode=ro&immutable=1", uri=True)) as old:
        since, until, salt = old.execute("SELECT start,until,salt FROM metadata").fetchone()
        if until >= end:
            raise ValueError("snapshot time has not advanced")
        if until <= start:
            return start, start, secrets.token_bytes(32)
        since = max(since, start)
        cutoff = max(since, until - 3600)
        window = (since, cutoff)
        db.executemany("INSERT INTO traffic VALUES (?,?,?)",
                       old.execute("SELECT at,size,requests FROM traffic WHERE at>=? AND at<?", window))
        db.executemany("INSERT INTO large VALUES (?,?,?,?,?,?)",
                       old.execute("SELECT at,edge,status,user_tag,account_tag,data FROM large WHERE at>=? AND at<?", window))
        return since, cutoff, salt


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--app-dir", type=Path, required=True)
    parser.add_argument("--edge-log", type=Path, required=True)
    parser.add_argument("--since", type=datetime.fromisoformat, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    if not args.since.tzinfo or not (args.app_dir / "sub2api.log").is_file() or not args.edge_log.is_file():
        parser.error("require zoned start time and both live logs")
    end = datetime.now(timezone.utc).replace(microsecond=0) - timedelta(seconds=15)
    start = max(args.since, end - timedelta(days=7))
    if start >= end:
        parser.error("empty window")
    errors = Counter()
    with tempfile.NamedTemporaryFile(dir=args.output.parent, delete=False) as temp:
        path = Path(temp.name)
    try:
        with closing(sqlite3.connect(path)) as db, db:
            db.executescript(SCHEMA)
            since, cutoff, salt = carry_history(db, args.output, int(start.timestamp()), int(end.timestamp()))
            # Read both sides across the boundary, including audit events that
            # precede completion. Only publish records from the refreshed range.
            read_from = datetime.fromtimestamp(max(since, cutoff - 3600), timezone.utc)
            app = records(args.app_dir.glob("sub2api*.log*"), read_from, end, True, errors, include_access=True)
            edge = records(args.edge_log.parent.glob(args.edge_log.name + "*"), read_from, end, False, errors)
            count = build(db, app, edge, salt, cutoff)
            if sum(errors.values()) > max(5, count // 20) or (not count and errors):
                raise ValueError("excessive log parsing errors")
            db.execute("INSERT INTO metadata VALUES (?,?,?,?)",
                       (since, int(end.timestamp()), salt, sum(errors.values())))
        owner = (args.app_dir / "sub2api.log").stat()
        if hasattr(os, "geteuid") and os.geteuid() == 0:
            os.chown(path, owner.st_uid, owner.st_gid)
        os.replace(path, args.output)
    finally:
        path.unlink(missing_ok=True)


if __name__ == "__main__":
    main()
