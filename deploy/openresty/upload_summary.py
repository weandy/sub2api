"""Summarize Responses uploads on the log host. Only aggregates leave memory."""
import argparse
import gzip
import hashlib
import json
import math
import re
from collections import Counter, defaultdict
from datetime import datetime, timedelta, timezone
from pathlib import Path

LARGE = {"10-20MB", ">20MB"}
ROUTES = {"/v1/responses", "/responses", "/backend-api/codex/responses"}
THRESHOLDS = (30, 60, 90, 120)


def records(paths, start, end, app, errors, *, include_access=False):
    for path in paths:
        if not path.is_file() or path.stat().st_mtime < start.timestamp():
            continue
        with (gzip.open if path.suffix == ".gz" else open)(path, "rb") as stream:
            for line in stream:
                if app and b"gateway.responses_diagnostics" not in line and b"security_audit.gateway_check_start" not in line:
                    if not include_access or (b"http.access" not in line and b"gateway.responses_upload" not in line):
                        continue
                try:
                    event = json.loads(line[line.index(b"{"):])
                    if app:
                        stamp = event.get("time") or line.split(None, 1)[0].decode()
                    else:
                        stamp = event["timestamp"]
                    at = datetime.fromisoformat(stamp)
                    if start <= at < end:
                        event["_at"] = int(at.timestamp())
                        yield event
                except (KeyError, TypeError, ValueError):
                    errors["app" if app else "edge"] += 1


def once(index, key, value):
    # A duplicate join key cannot safely identify either record.
    if key:
        index[key] = None if key in index else value


def ingress_id(event):
    value = event.get("ingress_id")
    if isinstance(value, str) and re.fullmatch("[0-9a-f]{32}", value):
        return value


def resolve_join(event, by_ingress, app_proxy):
    # On a pre-header disconnect only the independent proxy ID survives.
    # Reject ambiguous pairs even when the response header looks valid.
    key = event.get("join_id")
    ingress = ingress_id(event)
    if ingress in by_ingress:
        linked = by_ingress[ingress]
        if not linked or (key and linked != key):
            return None
        key = linked
    if key in app_proxy and (app_proxy[key] is None or (ingress and app_proxy[key] and app_proxy[key] != ingress)):
        return None
    return key


def legacy_probe_key(event):
    ingress = ingress_id(event)
    if ingress:
        return hashlib.sha256(f"{event['_at']}:{ingress}".encode()).hexdigest()


def edge_records(path, start, end, errors):
    # Optional, one-time migration of previously verified probe IDs. Keep the
    # index outside the rotation glob. New explicit classifications always win.
    index = path.with_suffix(".probe-index")
    keys = set()
    if index != path and index.is_file() and index.stat().st_mtime >= start.timestamp():
        keys = set(index.read_text(encoding="ascii").splitlines())
        if not all(re.fullmatch("[0-9a-f]{64}", k) for k in keys):
            raise ValueError("invalid legacy probe index")
    for event in records(path.parent.glob(path.name + "*"), start, end, False, errors):
        if keys and "automation" not in event and legacy_probe_key(event) in keys:
            event["automation"] = 1
        yield event


def is_probe(event):
    return type(event.get("automation")) is int and event["automation"] == 1


def summarize(app_events, edge_events):
    edges, accounts, reports = {}, {}, {}
    by_ingress, app_proxy, seen = {}, {}, Counter()
    pending = []
    without_progress = []
    ingress = Counter(requests=0, declared_large=0, declared_large_non_200=0, declared_large_no_join_id=0)
    for event in edge_events:
        probe = is_probe(event)
        if probe:
            ingress["excluded_probes"] += 1
            if event.get("content_length") in LARGE:
                ingress["excluded_large_probes"] += 1
        else:
            ingress["requests"] += 1
        if not probe and event.get("content_length") in LARGE:
            ingress["declared_large"] += 1
            if event.get("status") != 200:
                ingress["declared_large_non_200"] += 1
            if not event.get("join_id"):
                ingress["declared_large_no_join_id"] += 1
        node = event.get("edge") or ""
        label = node if re.fullmatch("[A-Z]{3}", node) else "unmarked"
        proxy = ingress_id(event)
        if proxy:
            seen[proxy] += 1
        pending.append((dict(join_id=event.get("join_id"), ingress_id=proxy, probe=probe), label, event.get("status")))

    totals = Counter(large_started=0, incomplete=0, complete_non_200=0, account_matched=0, gap_ge_5s=0)
    for seconds in THRESHOLDS:
        totals[f"ge_{seconds}s"] = 0
    for event in app_events:
        if event.get("stage") == "http" and event.get("path") in ROUTES and event.get("user_id"):
            # Process-local grouping only. No identity or hash is returned.
            once(accounts, event.get("request_id"), hash(str(event["user_id"])))
            continue
        diag = event.get("diagnostics")
        if isinstance(diag, dict) or "lifecycle" in event or "upload_ms" in event:
            once(by_ingress, ingress_id(event), event.get("join_id"))
            once(app_proxy, event.get("join_id"), ingress_id(event) or "")
        if not isinstance(diag, dict):
            continue
        progress = diag.get("body_progress")
        if not progress:
            if diag.get("declared_size") in LARGE:
                without_progress.append(event.get("join_id"))
            continue
        if not any(diag.get(key) in LARGE for key in ("declared_size", "wire_size", "decoded_size")):
            continue
        if not event.get("join_id"):
            totals["large_missing_id"] += 1
            continue
        once(reports, event["join_id"], (event["status"], diag["durations_ms"]["body_read"], progress))

    for event, label, status in pending:
        if seen[ingress_id(event)] <= 1:
            once(edges, resolve_join(event, by_ingress, app_proxy), (label, status, event["probe"]))

    for key in without_progress:
        matched = edges.get(key)
        if not matched or not matched[2]:
            totals["large_without_progress"] += 1

    durations = []
    nodes = defaultdict(Counter)
    affected = defaultdict(set)
    failures = Counter(requests=0, account_matched=0)
    failed_accounts = defaultdict(set)
    for key, report in reports.items():
        if report is None:
            totals["duplicate_large_ids"] += 1
            continue
        status, elapsed, progress = report
        label, edge_status, probe = edges.get(key) or ("unmatched", None, False)
        if probe:
            continue
        node = nodes[label]
        totals["large_started"] += 1
        node["started"] += 1
        account = accounts.get(key)
        if not progress["complete"]:
            totals["incomplete"] += 1
            node["incomplete"] += 1
            if progress["tail_wait_ms"] >= 5000:
                totals["incomplete_tail_ge_5s"] += 1
        elif status != 200:
            totals["complete_non_200"] += 1
        elif edge_status is not None and edge_status != 200:
            totals["app_200_edge_non_200"] += 1
        if not progress["complete"] or status != 200 or edge_status not in (None, 200):
            failures["requests"] += 1
            if account is not None:
                failures["account_matched"] += 1
                failed_accounts[0].add(account)
            for seconds in THRESHOLDS:
                if elapsed >= seconds * 1000:
                    failures[f"ge_{seconds}s"] += 1
                    if account is not None:
                        failed_accounts[seconds].add(account)
            continue
        if edge_status is None:
            totals["app_200_edge_unknown"] += 1
        durations.append(elapsed)
        node["complete_200"] += 1
        if progress["body_max_gap_ms"] >= 5000:
            totals["gap_ge_5s"] += 1
        if account is not None:
            totals["account_matched"] += 1
            affected[0].add(account)
        for seconds in THRESHOLDS:
            if elapsed >= seconds * 1000:
                field = f"ge_{seconds}s"
                totals[field] += 1
                node[field] += 1
                if account is not None:
                    affected[seconds].add(account)

    durations.sort()
    totals["complete_200"] = len(durations)
    for p in (50, 95):
        totals[f"p{p}_ms"] = durations[math.ceil(len(durations) * p / 100) - 1] if durations else None
    return {
        "ingress": ingress,
        "large_uploads": totals,
        "failed_uploads": failures,
        "distinct_failed_accounts": {f"ge_{s}s": len(failed_accounts[s]) for s in (0, *THRESHOLDS)},
        "edge": nodes,
        "distinct_accounts": {f"ge_{s}s": len(affected[s]) for s in (0, *THRESHOLDS)},
    }


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--app-dir", required=True, type=Path)
    parser.add_argument("--edge-log", required=True, type=Path)
    parser.add_argument("--since", type=datetime.fromisoformat, required=True)
    args = parser.parse_args()
    if not args.since.tzinfo or not (args.app_dir / "sub2api.log").is_file() or not args.edge_log.is_file():
        parser.error("require timestamp with zone and both live logs")
    end = datetime.now(timezone.utc) - timedelta(seconds=15)
    start = max(args.since, end - timedelta(hours=24))
    if start >= end:
        parser.error("no completed reporting window")
    errors = Counter()
    app = records(args.app_dir.glob("sub2api*.log*"), start, end, True, errors, include_access=True)
    edge = edge_records(args.edge_log, start, end, errors)
    result = summarize(app, edge)
    result.update(start=start.isoformat(), end=end.isoformat(), parse_errors=errors)
    print(json.dumps(result, sort_keys=True))


if __name__ == "__main__":
    main()
