"""Publish a seven-day, payload-free Responses database for the local ops API."""
import argparse
import observations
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

from listener_tcp import PEERS, TABLE
from upload_links import insert_link, link_tags, merge_detail, read_listener
from upload_summary import LARGE, ROUTES, edge_records, ingress_id, is_probe, once, records, resolve_join

SIZES = {"unknown", "0", "0-1MB", "1-5MB", "5-10MB", *LARGE}
CATEGORIES = ("instructions", "text", "inline_image", "inline_file", "reference",
              "tool_schema", "tool_call", "tool_result", "reasoning", "other")
SHAPE_SIZES = {"0", "0-1KB", "1-16KB", "16-256KB", "256KB-1MB", *SIZES}
SCHEMA = observations.SCHEMA + TABLE + """;
CREATE TABLE probes (at INTEGER, event_tag BLOB PRIMARY KEY, size TEXT, large INTEGER);
CREATE INDEX probes_time ON probes(at,size);
CREATE TABLE transfers (at INTEGER, event_tag BLOB PRIMARY KEY, body_bytes INTEGER, phases TEXT);
CREATE INDEX transfers_time ON transfers(at);
CREATE TABLE wait_factors (at INTEGER, event_tag BLOB PRIMARY KEY, uncached INTEGER,
 active INTEGER, capacity INTEGER, previous_ms INTEGER, growth_bytes INTEGER, repeated_bp INTEGER);
CREATE INDEX wait_factors_time ON wait_factors(at);
CREATE TABLE wait_details (at INTEGER, event_tag BLOB PRIMARY KEY, input_tokens INTEGER,
                           comparison_tag BLOB, startup TEXT);
CREATE INDEX wait_details_time ON wait_details(at);
CREATE TABLE network (at INTEGER, event_tag BLOB PRIMARY KEY, path TEXT, edge TEXT, size TEXT,
                      status INTEGER, protocol TEXT, rtt TEXT, rttvar TEXT, reuse TEXT);
CREATE INDEX network_by_time ON network(at);
CREATE TABLE upload_links (at INTEGER, event_tag BLOB PRIMARY KEY, connection_tag BLOB, exit_tag BLOB, detail TEXT);
CREATE INDEX links_by_time ON upload_links(at);
CREATE TABLE metadata (start INTEGER, until INTEGER, salt BLOB, parse_errors INTEGER);
CREATE TABLE traffic (at INTEGER, size TEXT, requests INTEGER, PRIMARY KEY(at,size));
CREATE TABLE lifecycle (at INTEGER, event_tag BLOB PRIMARY KEY, status INTEGER, app_status INTEGER, data TEXT);
CREATE INDEX lifecycle_by_time ON lifecycle(at);
CREATE TABLE workloads (at INTEGER, event_tag BLOB PRIMARY KEY, account_tag BLOB NOT NULL,
                        model TEXT, requested_effort TEXT, effort TEXT, tier TEXT, observed_tier TEXT,
                        input TEXT, output TEXT, read TEXT, creation TEXT, ratio TEXT, stream INTEGER,
                        wait_ms INTEGER, visible_ms INTEGER, tokens_per_s INTEGER, is_large INTEGER);
CREATE INDEX workloads_by_account ON workloads(account_tag,at);
CREATE INDEX workloads_by_time ON workloads(at);
CREATE TABLE uploads (at INTEGER, edge TEXT, size TEXT, user_tag BLOB, event_tag BLOB PRIMARY KEY,
                      read_ms INTEGER, kbps INTEGER);
CREATE INDEX uploads_by_time ON uploads(at);
CREATE INDEX uploads_by_user ON uploads(user_tag,at);
CREATE INDEX uploads_by_group ON uploads(edge,size,at);
CREATE TABLE upload_window (since INTEGER, compact_since INTEGER);
CREATE TEMP TABLE proxy_ingress (token BLOB PRIMARY KEY);
CREATE TEMP TABLE prior_uploads (token BLOB PRIMARY KEY, at INTEGER, edge TEXT, size TEXT, user_tag BLOB);
CREATE TEMP TABLE prior_large (token BLOB PRIMARY KEY, at INTEGER, edge TEXT, status INTEGER, user_tag BLOB);
CREATE TABLE large (at INTEGER, edge TEXT, status INTEGER, user_tag BLOB, account_tag BLOB,
                    data TEXT, event_tag BLOB, speed_band INTEGER);
CREATE INDEX by_time ON large(at);
CREATE INDEX by_user ON large(user_tag,at) WHERE user_tag IS NOT NULL;
CREATE INDEX by_account ON large(account_tag,at) WHERE account_tag IS NOT NULL;
"""


def tag(salt, kind, value):
    if type(value) is int and value > 0:
        return hmac.digest(salt, f"{kind}:{value}".encode(), hashlib.sha256)


def speed_band(diag):
    # Decimal MB/s. Compare bytes per millisecond before any rounding.
    progress = diag.get("body_progress", {})
    received = progress.get("body_received_bytes")
    elapsed = diag.get("durations_ms", {}).get("body_read")
    if progress.get("complete") is not True or type(received) is not int or type(elapsed) is not int:
        return None
    if not (0 < received < 2**63 and 0 < elapsed < 2**63):
        return None
    return sum(received >= elapsed * limit for limit in (500, 1000, 2000, 5000))


def upload_timing(event):
    """Full diagnostic or compact unsampled read. Speeds are decimal kB/s."""
    if event.get("status") != 200:
        return None, None
    diag = event.get("diagnostics")
    if isinstance(diag, dict):
        p = diag.get("body_progress", {})
        n = p.get("body_received_bytes")
        if p.get("complete") is not True or type(n) is not int or not 0 < n < 2**63:
            return None, None
        ms = diag.get("durations_ms", {}).get("body_read")
        speed = n // ms if type(ms) is int and ms > 0 else None
    else:
        ms, speed = event.get("upload_ms"), event.get("upload_kBps")
    if type(ms) is int and ms == 0:
        return 0, None
    if type(ms) is int and 0 < ms < 2**63 and type(speed) is int and 0 <= speed < 2**63:
        return ms, speed
    return None, None


CURVE = ("at_256kb_ms", "at_512kb_ms", "at_25_ms", "at_50_ms", "at_75_ms", "at_90_ms",
         "first_half_kbps", "second_half_kbps", "tail_kbps", "measured_ms", "slow_ms",
         "longest_slow_ms", "gap_lt50", "gap_50_100", "gap_100_250", "gap_250_1000",
         "gap_ge1000", "first_data_ms")


def transport(event):
    protocol = event.get("protocol")
    rtt = event.get("peer_rtt")
    return dict(protocol=protocol if protocol in ("HTTP/1.0", "HTTP/1.1", "HTTP/2.0", "HTTP/3.0") else "unknown",
                peer_rtt=rtt if rtt in ("lt10", "10-50", "50-100", "100-200", "ge200") else "unknown",
                generation="v1" if event.get("ingress_generation") == "v1" else "unknown")


def network_fields(event):
    path = event.get("peer_path")
    if event.get("network_version") != "v2" or path not in ("cloudflare", "proxy", "direct", "unverified"):
        return None
    if path == "direct" and event.get("cdn") in ("dooki", "axisnow"):
        path = "proxy"
    peer = transport(event)
    variation, reuse = event.get("peer_rttvar"), event.get("connection_use")
    if peer["protocol"] not in ("HTTP/1.0", "HTTP/1.1", "HTTP/2.0"):
        variation, reuse, peer["peer_rtt"] = None, None, "unknown"
    return (path, peer["protocol"], peer["peer_rtt"],
            variation if variation in ("lt5", "5-20", "20-50", "ge50") else "unknown",
            reuse if reuse in ("first", "reused") else "unknown")


def metrics(diag, peer=None):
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
    curve = p.get("curve")
    if isinstance(curve, dict):
        out["curve"] = {k: curve[k] for k in CURVE if type(curve.get(k)) is int and 0 <= curve[k] < 2**63}
        out["transport"] = peer or transport({})
    if diag.get("shape_status") == "ok":
        shape = diag.get("shape", {})
        out["shape"] = {k: shape[k]["bytes"] for k in CATEGORIES
                        if k in shape and shape[k].get("bytes") in SHAPE_SIZES}
    return json.dumps(out, separators=(",", ":"), allow_nan=False)


OFFSETS = ("body_eof", "forward", "first_frame", "first_flush", "first_text", "first_tool",
           "first_reasoning", "first_visible_output", "first_content_flush", "last_content")
QUALITY = ("keepalive_count", "upstream_keepalive_count", "max_content_gap_ms", "content_gap_5s_count",
           "downstream_write_ms", "max_downstream_write_ms")
TERMINALS = {"unknown", "non_stream", "completed", "done", "failed", "incomplete", "error", "timeout", "eof", "canceled"}
DISCONNECTS = {"entry", "read_begin", "body_eof", "forward", "first_frame", "first_visible_output", "first_content_flush"}


def lifecycle(event):
    # Only new full records carry quality. Legacy slow samples must not bias
    # the all-request population, even during an incremental upgrade.
    diag = event.get("diagnostics") or {}
    summary = event.get("lifecycle") or {}
    quality = diag.get("quality") or summary.get("quality")
    if not isinstance(quality, dict) or quality.get("terminal_state") not in TERMINALS:
        return None
    offsets = diag.get("offsets_ms", summary)
    out = {key: offsets.get(key) for key in OFFSETS}
    out["total"] = diag.get("durations_ms", summary).get("total")
    out["sends"] = diag.get("sends", summary.get("sends"))
    out["body_read"] = diag.get("durations_ms", {}).get("body_read", event.get("upload_ms"))
    if out["sends"] == 1:
        if not diag:
            out.update({key: summary.get(key) for key in ("send", "header", "write", "wait_header")})
        elif len(diag.get("attempts", [])) == 1:
            a = diag["attempts"][0]
            out.update(send=a.get("start_ms"), write=a.get("write_ms"), wait_header=a.get("wait_header_ms"))
            if a.get("status") and type(out["send"]) is int and type(a.get("elapsed_ms")) is int:
                out["header"] = out["send"] + a["elapsed_ms"]
    out.update({k: quality.get(k) for k in QUALITY})
    out = {k: v for k, v in out.items() if type(v) is int and 0 <= v < 2**63}
    out["terminal_state"] = quality["terminal_state"]
    if quality.get("disconnect_stage") in DISCONNECTS:
        out["disconnect_stage"] = quality["disconnect_stage"]
    rate = quality.get("output_tokens_per_second")
    if type(rate) in (int, float) and 0 < rate < 2**63:
        out["output_tokens_per_second"] = round(rate, 2)
    return json.dumps(out, separators=(",", ":"), allow_nan=False)


MODELS = ("gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra", "gpt-6.1-sol",
          "gpt-6-sol", "gpt-6-luna", "gpt-6-astra", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna",
          "gpt-5.5", "gpt-5.5-pro", "gpt-5.4", "gpt-5.4-mini", "gpt-5.3-codex", "gpt-5.3-codex-spark",
          "gpt-5.2", "gpt-5.2-codex", "codex-auto-review", "other")
EFFORTS = ("none", "minimal", "low", "medium", "high", "xhigh", "max", "other")
TIERS = ("auto", "default", "flex", "priority", "scale", "ultrafast", "other")
TOKENS = ("0", "lt1k", "1-8k", "8-32k", "32-128k", "128-256k", "ge256k")
RATIOS = ("0", "lt50", "50-90", "ge90")


def transfer(event, summary):
    """Wire bytes and non-overlapping subintervals, never raw headers or IDs."""
    diag = event.get("diagnostics")
    progress = diag.get("body_progress") if diag else event["lifecycle"]
    received = None
    if progress and (not diag or progress.get("complete") is True):
        value = progress.get("body_received_bytes")
        if type(value) is int and 0 < value < 2**63:
            received = value
    timing = json.loads(summary)
    phases = {}
    if timing.get("sends") == 1 and "wait_header" in timing and "header" in timing:
        if diag:
            attempt = diag["attempts"][0]
            for name in ("connect", "wait_byte", "header_read"):
                phases[name] = attempt.get(name + "_ms")
            # Older full reports measured the first byte from Client.Do start.
            # Derive the two intervals only when the original clocks agree.
            first = attempt.get("first_byte_ms")
            if "wait_byte_ms" not in attempt and type(first) is int and first >= 0:
                remaining = attempt["elapsed_ms"] - first
                if 0 <= remaining <= timing["wait_header"]:
                    phases.update(header_read=remaining, wait_byte=timing["wait_header"] - remaining)
        else:
            for name in ("connect", "wait_byte", "header_read"):
                phases[name] = progress.get(name)
        header = timing["header"]
        frame = timing.get("first_frame")
        visible = timing.get("first_visible_output")
        if frame is not None and frame >= header:
            phases["header_to_frame"] = frame - header
            if visible is not None and visible >= frame:
                phases["frame_to_visible"] = visible - frame
    phases = {k: v for k, v in phases.items() if type(v) is int and 0 <= v < 2**63}
    return received, json.dumps(phases, separators=(",", ":"))


def workload(event, summary):
    source = event.get("diagnostics") or event.get("lifecycle") or {}
    profile = source.get("workload")
    if (not isinstance(profile, dict) or event.get("status") != 200 or
            event.get("single_send_account_verified") is not True or source.get("sends") != 1):
        return None
    timing = json.loads(summary)
    stream = profile.get("stream")
    if type(stream) is not bool or "disconnect_stage" in timing or "wait_header" not in timing:
        return None
    if timing["terminal_state"] not in (("completed", "done") if stream else ("non_stream",)):
        return None
    visible = timing.get("first_visible_output")
    send = timing.get("send")
    elapsed = visible - send if send is not None and visible is not None and visible >= send else None
    rate = timing.get("output_tokens_per_second")

    def bucket(key, choices):
        value = profile.get(key)
        return value if value in choices else "unknown"

    return (bucket("model", MODELS), bucket("requested_effort", EFFORTS), bucket("effort", EFFORTS),
            bucket("tier", TIERS), bucket("observed_tier", TIERS), bucket("input", TOKENS),
            bucket("output", TOKENS), bucket("read", TOKENS), bucket("creation", TOKENS),
            bucket("ratio", RATIOS), stream, timing["wait_header"], elapsed, int(rate) if rate else None)


def wait_factors(event, turn):
    """No raw session keys or fingerprints. Missing measurements stay NULL."""
    source = event.get("diagnostics") or event["lifecycle"]
    profile = source["workload"]

    def number(value, minimum=0):
        if type(value) is int and minimum <= value < 2**31:
            return value

    uncached = number(profile.get("uncached_tokens"))
    active = number(profile.get("account_active"), 1)
    capacity = number(profile.get("account_limit"), 1)
    if active is None or capacity is None:
        active = capacity = None
    previous = growth = repeated = None
    if turn:
        session = source["session"]
        previous = number(session.get("previous_wait_ms"))
        # The gateway only emits a comparison for a matching execution profile.
        if previous is not None and turn[2] is not None and turn[8:11] == (False, False, False):
            growth = turn[2]
            if turn[5] is not None:
                # Reserve zero for no matches, even below one basis point.
                repeated = max(1, turn[5] * 10000 // turn[1]) if turn[5] else 0
        else:
            previous = None
    if uncached is not None or active is not None or previous is not None:
        return uncached, active, capacity, previous, growth, repeated


def wait_details(event, turn, salt, summary):
    """Keep new measurements separate so pre-upgrade overlap stays byte-identical."""
    source = event.get("diagnostics") or event["lifecycle"]
    profile = source["workload"]
    total = profile.get("input_tokens")
    if type(total) is not int or not 0 < total < 2**31:
        total = None
    comparison = None
    if turn and total:
        value = source["session"].get("comparison_tag")
        if isinstance(value, str) and re.fullmatch("[a-f0-9]{24}", value):
            comparison = hmac.digest(salt, ("comparison:" + value).encode(), hashlib.sha256)

    startup = None
    raw = source["quality"].get("startup")
    if profile["stream"] and isinstance(raw, dict):
        timing = json.loads(summary)
        header, visible = timing.get("header"), timing.get("first_visible_output")
        offsets = source.get("offsets_ms", source)
        if header is not None and visible is not None and header <= visible:
            values = {"visible": visible - header}
            for name in ("frame", "created", "progress", "heartbeat", "reasoning", "tool", "text"):
                # Offsets can tie within one millisecond. Check actual event order.
                if name in ("frame", "reasoning", "tool", "text") and raw.get(name) is not True:
                    continue
                value = offsets.get("first_" + name)
                if type(value) is int and header <= value <= visible:
                    values[name] = value - header
            flush = timing.get("first_content_flush")
            if flush is not None and flush >= visible:
                values["flush"] = flush - visible
            for name in ("heartbeats", "max_gap_ms"):
                value = raw.get(name)
                if type(value) is int and 0 <= value < 2**63:
                    values[name] = value
            if raw.get("after") in ("created", "progress", "heartbeat", "reasoning", "tool", "other"):
                values["after"] = raw["after"]
            startup = json.dumps(values, separators=(",", ":"))
    if total is not None or startup is not None:
        return total, comparison, startup


def build(db, app_events, edge_events, salt, cutoff, listener=None):
    db.execute("CREATE TEMP TABLE IF NOT EXISTS linked (at INTEGER, token BLOB, PRIMARY KEY(at,token))")
    turns = {}
    users, accounts, diagnostics, timings = {}, {}, {}, {}
    app_counts, proxy_counts = Counter(), Counter()
    by_ingress, summaries, app_proxy = {}, {}, {}
    orphans = []
    first_compact = None
    for event in app_events:
        if event.get("path") in ROUTES and event.get("method") == "POST":
            key = event.get("request_id")
            if event.get("stage") == "http":
                once(users, key, tag(salt, "user", event.get("user_id")))
            if event.get("component") == "http.access" and "errors" not in event:
                once(accounts, key, tag(salt, "account", event.get("account_id")))
        diag = event.get("diagnostics")
        key = event.get("join_id")
        if key and (isinstance(diag, dict) or "upload_ms" in event or "lifecycle" in event):
            proxy = ingress_id(event)
            once(by_ingress, proxy, key)
            once(app_proxy, key, proxy or "")
            summary = lifecycle(event)
            turns[key] = observations.session(event, salt)
            if summary:
                profile = workload(event, summary)
                factors = wait_factors(event, turns[key]) if profile else None
                details = wait_details(event, turns[key], salt, summary) if profile else None
                summaries[key] = (event.get("status"), summary, profile, transfer(event, summary), factors, details)
            app_counts[key] += 1
            timings[key] = upload_timing(event)
            if "upload_ms" in event and "_at" in event and event["_at"] >= cutoff:
                first_compact = min(first_compact or event["_at"], event["_at"])
        if not isinstance(diag, dict):
            continue
        if any(diag.get(k) in LARGE for k in ("declared_size", "wire_size", "decoded_size")):
            if not key or key in diagnostics:
                orphans.append((event["_at"], None))
                continue
            verified = (event.get("single_send_account_verified") is True and
                        diag.get("sends") == 1 and len(diag.get("attempts", [])) == 1)
            diagnostics[key] = (event["_at"], diag, verified, speed_band(diag))

    if first_compact is not None:
        db.execute("UPDATE upload_window SET compact_since=coalesce(compact_since,?)", (first_compact,))
    traffic, joins, identities = Counter(), Counter(), Counter()
    pending = []
    for event in edge_events:
        proxy = ingress_id(event)
        if proxy:
            proxy_counts[proxy] += 1
        key = resolve_join(event, by_ingress, app_proxy)
        size = event.get("content_length")
        if size not in SIZES:
            size = "unknown"
        status = event["status"]
        at = event["_at"]
        if at >= cutoff:
            traffic[at, size] += 1
        if key:
            joins[key] += 1
        network = network_fields(event) if at >= cutoff else None
        if size in LARGE or key in diagnostics or (key and at >= cutoff) or network or is_probe(event):
            node = event.get("edge") or ""
            if event.get("network_version") == "v2" and event.get("peer_path") != "cloudflare":
                node = ""
            identity = event.get("join_id") or ("proxy:" + proxy if proxy else None)
            identities[identity] += 1
            tags = link_tags(event.get("link"), network[0], salt) if network and network[1] in (
                "HTTP/1.0", "HTTP/1.1", "HTTP/2.0") else None
            pending.append((key, proxy, identity, at, node if re.fullmatch("[A-Z]{3}", node) else "", status, size,
                            transport(event) if key in diagnostics else None, network, tags, observations.ingress(event), is_probe(event)))

    db.executemany("INSERT INTO traffic VALUES (?,?,?)",
                   ((at, size, n) for (at, size), n in traffic.items()))
    for key, proxy, identity, at, edge, status, size, peer, network, tags, visitor, probe in pending:
        if proxy and proxy_counts[proxy] != 1:
            key = None
        token = hmac.digest(salt, ("ingress:" + identity).encode(), hashlib.sha256) if identity else None
        unique = token and identities[identity] == 1 and (not proxy or proxy_counts[proxy] == 1)
        if probe and unique and at >= cutoff:
            db.execute("INSERT INTO probes VALUES (?,?,?,?)",
                       (at, token, size, size in LARGE or (key in diagnostics and app_counts[key] == joins[key] == 1)))
        if network and unique:
            db.execute("INSERT INTO network VALUES (?,?,?,?,?,?,?,?,?,?)",
                       (at, token, network[0], edge, size, status, *network[1:]))
            report = diagnostics[key][1] if key in diagnostics and joins[key] == 1 and app_counts[key] == 1 else None
            insert_link(db, listener, token, at, tags, report, network)
            if visitor:
                turn = turns.get(key) if status == 200 and joins[key] == 1 and app_counts[key] == 1 else None
                db.execute("INSERT INTO observations VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
                           (at, token, *visitor, size in LARGE or report is not None, *(turn or (None,) * 13)))
        user = users.get(key)
        eligible = at >= cutoff and key and joins[key] == 1 and app_counts[key] <= 1
        if eligible and key in summaries:
            app_status, summary, profile, measurement, factors, details = summaries[key]
            if unique and status == app_status == 200:
                db.execute("INSERT INTO transfers VALUES (?,?,?,?)", (at, token, *measurement))
            if profile and status == 200 and accounts.get(key):
                db.execute("INSERT INTO workloads VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
                           (at, token, accounts[key], *profile, size in LARGE or key in diagnostics))
                if unique and details:
                    db.execute("INSERT INTO wait_details VALUES (?,?,?,?,?)", (at, token, *details))
                if unique and factors:
                    db.execute("INSERT INTO wait_factors VALUES (?,?,?,?,?,?,?,?)", (at, token, *factors))
            db.execute("INSERT INTO lifecycle VALUES (?,?,?,?,?)", (at, token, status, app_status, summary))
        if eligible and key not in users:
            # A long stream can outlive the audit lookback. Reuse a verified
            # identity only on the same ingress, never on conflicting audits.
            prior = db.execute("SELECT user_tag FROM prior_uploads WHERE token=? AND at=? AND edge=? AND size=?",
                               (token, at, edge, size)).fetchone()
            if not prior and key in diagnostics and app_counts[key] == 1:
                # Pre-upgrade and non-200 rows exist only in the large table.
                prior = db.execute("SELECT user_tag FROM prior_large WHERE token=? AND at=? AND edge=? AND status=?",
                                   (token, at, edge, status)).fetchone()
            if prior:
                user = prior[0]
        if eligible and status == 200 and user:
            ms, speed = timings.get(key, (None, None))
            db.execute("INSERT INTO uploads VALUES (?,?,?,?,?,?,?)", (at, edge, size, user, token, ms, speed))
        if size not in LARGE and key not in diagnostics:
            continue
        matched = diagnostics.pop(key, None) if joins[key] == 1 and app_counts[key] == 1 else None
        if matched:
            db.execute("INSERT INTO linked VALUES (?,?)", (matched[0], orphan_tag(salt, key)))
        if matched and matched[0] < cutoff <= at:
            # Reconcile a late ingress with a previously retained app-only row.
            db.execute("DELETE FROM large WHERE status IS NULL AND at=? AND event_tag=?",
                       (matched[0], orphan_tag(salt, key)))
        if at < cutoff or (size not in LARGE and not matched):
            continue
        if identity and identity.startswith("proxy:") and proxy_counts[proxy] == 1:
            db.execute("INSERT INTO proxy_ingress VALUES (?)", (token,))
        db.execute("INSERT INTO large VALUES (?,?,?,?,?,?,?,?)", (
            at, edge, status, user if matched else None,
            accounts.get(key) if matched and matched[2] else None, metrics(matched[1], peer) if matched else None, token,
            matched[3] if matched and status == 200 else None))
    # Without a unique ingress match, count the observation separately. It may
    # describe an already-counted 499. Never assign it to an ingress by time.
    for key, entry in diagnostics.items():
        orphans.append((entry[0], orphan_tag(salt, key)))
    db.executemany("INSERT INTO large(at,event_tag) VALUES (?,?)",
                   ((at, token) for at, token in orphans if at >= cutoff))
    return sum(traffic.values())


def orphan_tag(salt, key):
    return hmac.digest(salt, ("orphan:" + key).encode(), hashlib.sha256)


def large_columns(db):
    return {row[1] for row in db.execute("PRAGMA table_info(large)")}


def has_uploads(db):
    return db.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name='uploads'").fetchone() is not None


def has_lifecycle(db):
    return db.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name='lifecycle'").fetchone() is not None


def has_workloads(db):
    return db.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name='workloads'").fetchone() is not None


def has_table(db, name):
    return db.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", (name,)).fetchone() is not None


def import_listener(db, source, since, end):
    # Read only finalized minutes. Keep prior samples through sampler outages.
    try:
        if not source or not source.is_file():
            return
        with closing(sqlite3.connect(source.resolve().as_uri() + "?mode=ro", uri=True, timeout=1)) as listener:
            listener.execute("PRAGMA trusted_schema=OFF")
            rows = listener.execute("SELECT * FROM listener_tcp WHERE at>=? AND at+60<=?", (since, end)).fetchall()
    except (OSError, sqlite3.DatabaseError):
        print("listener TCP samples unavailable")
        return
    for row in rows:
        if (len(row) == 8 and row[1] in PEERS and
                all(type(v) is int and 0 <= v < 2**48 for v in (row[0], *row[2:])) and row[0] % 60 == 0):
            db.execute("INSERT OR IGNORE INTO listener_tcp VALUES (?,?,?,?,?,?,?,?)", row)


def verify_overlap(db, output, cutoff):
    if not output.exists():
        return
    # A valid but truncated input can produce zero parse errors. Refuse to
    # replace the snapshot if even one old ingress bucket would shrink.
    with closing(sqlite3.connect(output.resolve().as_uri() + "?mode=ro&immutable=1", uri=True)) as old:
        for at, size, n in old.execute("SELECT at,size,requests FROM traffic WHERE at>=?", (cutoff,)):
            row = db.execute("SELECT requests FROM traffic WHERE at=? AND size=?", (at, size)).fetchone()
            if not row or row[0] < n:
                raise ValueError("incomplete ingress log overlap")
        for table in ("transfers", "probes", "wait_factors", "wait_details"):
            if has_table(old, table):
                for prior in old.execute(f"SELECT * FROM {table} WHERE at>=?", (cutoff,)):
                    current = db.execute(f"SELECT * FROM {table} WHERE event_tag=?", (prior[1],)).fetchone()
                    # A late app report can establish a large wire/decoded
                    # size for a probe with no declared Content-Length.
                    if table == "probes" and prior[3] == 0 and current == (*prior[:3], 1):
                        continue
                    if current != prior:
                        raise ValueError(f"incomplete {table} overlap")
        if has_uploads(old):
            for token, *prior in old.execute(
                    "SELECT event_tag,at,edge,size,user_tag,read_ms,kbps FROM uploads WHERE at>=?", (cutoff,)):
                current = db.execute("SELECT at,edge,size,user_tag,read_ms,kbps FROM uploads WHERE event_tag=?",
                                     (token,)).fetchone()
                if not current or any(x is not None and x != y for x, y in zip(prior, current)):
                    raise ValueError("incomplete upload log overlap")
        if has_lifecycle(old):
            for token, *prior in old.execute(
                    "SELECT event_tag,at,status,app_status,data FROM lifecycle WHERE at>=?", (cutoff,)):
                current = db.execute("SELECT at,status,app_status,data FROM lifecycle WHERE event_tag=?", (token,)).fetchone()
                if not current or list(current) != prior:
                    raise ValueError("incomplete lifecycle log overlap")
        if has_table(old, "observations"):
            for prior in old.execute("SELECT * FROM observations WHERE at>=?", (cutoff,)):
                current = db.execute("SELECT * FROM observations WHERE event_tag=?", (prior[1],)).fetchone()
                if not current or prior[:7] != current[:7] or prior[7] > current[7] or (prior[8] and prior[8:] != current[8:]):
                    raise ValueError("incomplete observations overlap")
        if has_table(old, "network"):
            for prior in old.execute("SELECT * FROM network WHERE at>=?", (cutoff,)):
                if db.execute("SELECT * FROM network WHERE event_tag=?", (prior[1],)).fetchone() != prior:
                    raise ValueError("incomplete network log overlap")
        if has_table(old, "upload_links"):
            for at, token, conn, exit_tag, detail in old.execute("SELECT * FROM upload_links WHERE at>=?", (cutoff,)):
                current = db.execute("SELECT at,connection_tag,exit_tag,detail FROM upload_links WHERE event_tag=?",
                                     (token,)).fetchone()
                if not current or current[:3] != (at, conn, exit_tag) or (detail and not current[3]):
                    raise ValueError("incomplete upload link overlap")
                if detail:
                    merged = merge_detail(detail, current[3])
                    if merged != current[3]:
                        db.execute("UPDATE upload_links SET detail=? WHERE event_tag=?", (merged, token))
        if has_workloads(old):
            for prior in old.execute("SELECT * FROM workloads WHERE at>=?", (cutoff,)):
                current = db.execute("SELECT * FROM workloads WHERE event_tag=?", (prior[1],)).fetchone()
                if current != prior:
                    raise ValueError("incomplete workload log overlap")
        # Check the multiset of actual observations. Extra rows in the same
        # second cannot compensate for a missing timing, identity or edge.
        available = large_columns(old)
        tagged = "event_tag" in available
        identity = "at,status,edge,event_tag" if tagged else "at,status,edge"
        # Missing fields may be filled by late events. Every already observed
        # value must still be present for the same ingress identity.
        columns = ["data", "user_tag"] + (["account_tag"] if tagged else [])
        if "speed_band" in available:
            columns.append("speed_band")
        for column in [None, *columns]:
            sql = f"SELECT {identity}"
            if column:
                sql += f",{column}"
            sql += " FROM large WHERE status IS NOT NULL AND at>=?"
            if column:
                sql += f" AND {column} IS NOT NULL"
            remaining = Counter(db.execute(sql, (cutoff,)))
            untagged = Counter()
            for row in old.execute(sql, (cutoff,)):
                # The legacy collector could read a new pre-header 499 before
                # upgrade. Reserve exact matches first. Only a unique proxy
                # ingress may replace a missing NULL tag, never a UUID row.
                if tagged and column is None and row[3] is None:
                    untagged[row[:3]] += 1
                    continue
                remaining[row] -= 1
                if remaining[row] < 0:
                    raise ValueError("incomplete diagnostic log overlap")
            if untagged:
                proxies = {r[0] for r in db.execute("SELECT token FROM proxy_ingress")}
                for row, n in remaining.items():
                    if row[3] is None or row[3] in proxies:
                        untagged[row[:3]] -= n
                if any(n > 0 for n in untagged.values()):
                    raise ValueError("incomplete diagnostic log overlap")
        orphan_fields = "at,event_tag" if tagged else "at"
        sql = f"SELECT {orphan_fields} FROM large WHERE status IS NULL AND at>=?"
        remaining = Counter(db.execute(sql, (cutoff,)))
        for row in old.execute(sql, (cutoff,)):
            remaining[row] -= 1
            if remaining[row] >= 0:
                continue
            if not tagged or not db.execute("SELECT 1 FROM linked WHERE at=? AND token=?", row).fetchone():
                raise ValueError("incomplete app-only log overlap")


def carry_history(db, output, start, end, *, rebuild=False):
    # Re-read the most recent hour for late access/diagnostic pairs. Copy only
    # retained rows into a fresh file so expired data never lives in free pages.
    db.execute("INSERT INTO upload_window VALUES (?,NULL)", (start,))
    if not output.exists():
        return start, start, secrets.token_bytes(32)
    with closing(sqlite3.connect(output.resolve().as_uri() + "?mode=ro&immutable=1", uri=True)) as old:
        since, until, salt = old.execute("SELECT start,until,salt FROM metadata").fetchone()
        if until >= end:
            raise ValueError("snapshot time has not advanced")
        if until <= start:
            # Long-term source history uses this salt for user joins across gaps.
            return start, start, salt
        since = max(since, start)
        if has_table(old, "listener_tcp"):
            db.executemany("INSERT INTO listener_tcp VALUES (?,?,?,?,?,?,?,?)",
                           old.execute("SELECT * FROM listener_tcp WHERE at>=?", (since,)))
        available = large_columns(old)
        db.execute("UPDATE upload_window SET since=?", (since,))
        if rebuild or "event_tag" not in available:
            # Rebuild pre-release snapshots without reusing unverified account
            # labels. verify_overlap still protects their original observations.
            return since, since, salt
        cutoff = max(since, until - 3600)
        window = (since, cutoff)
        for table, fields in (("transfers", 4), ("probes", 4), ("wait_factors", 8), ("wait_details", 5)):
            if has_table(old, table):
                placeholders = ",".join(["?"] * fields)
                db.executemany(f"INSERT INTO {table} VALUES ({placeholders})",
                               old.execute(f"SELECT * FROM {table} WHERE at>=? AND at<?", window))
        if has_table(old, "observations"):
            db.executemany("INSERT INTO observations VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
                           old.execute("SELECT * FROM observations WHERE at>=? AND at<?", window))
        if has_table(old, "upload_links"):
            db.executemany("INSERT INTO upload_links VALUES (?,?,?,?,?)",
                           old.execute("SELECT * FROM upload_links WHERE at>=? AND at<?", window))
        if has_table(old, "network"):
            db.executemany("INSERT INTO network VALUES (?,?,?,?,?,?,?,?,?,?)",
                           old.execute("SELECT * FROM network WHERE at>=? AND at<?", window))
        if has_workloads(old):
            db.executemany("INSERT INTO workloads VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
                           old.execute("SELECT * FROM workloads WHERE at>=? AND at<?", window))
        if has_lifecycle(old):
            db.executemany("INSERT INTO lifecycle VALUES (?,?,?,?,?)",
                           old.execute("SELECT at,event_tag,status,app_status,data FROM lifecycle "
                                       "WHERE at>=? AND at<?", window))
        db.executemany("INSERT INTO prior_large VALUES (?,?,?,?,?)",
                       old.execute("SELECT event_tag,at,edge,status,user_tag FROM large WHERE at>=? "
                                   "AND event_tag IS NOT NULL AND user_tag IS NOT NULL AND status IS NOT NULL",
                                   (cutoff,)))
        if has_uploads(old):
            if old.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name='upload_window'").fetchone():
                coverage = old.execute("SELECT since,compact_since FROM upload_window").fetchone()
                if coverage:
                    db.execute("UPDATE upload_window SET since=?,compact_since=?", (max(since, coverage[0]), coverage[1]))
            db.executemany("INSERT INTO uploads VALUES (?,?,?,?,?,?,?)",
                           old.execute("SELECT at,edge,size,user_tag,event_tag,read_ms,kbps FROM uploads "
                                       "WHERE at>=? AND at<?", window))
            db.executemany("INSERT INTO prior_uploads VALUES (?,?,?,?,?)",
                           old.execute("SELECT event_tag,at,edge,size,user_tag FROM uploads WHERE at>=?", (cutoff,)))
        else:
            db.execute("UPDATE upload_window SET since=?", (cutoff,))
        db.executemany("INSERT INTO traffic VALUES (?,?,?)",
                       old.execute("SELECT at,size,requests FROM traffic WHERE at>=? AND at<?", window))
        band = "speed_band" if "speed_band" in available else "NULL"
        db.executemany("INSERT INTO large VALUES (?,?,?,?,?,?,?,?)",
                       old.execute(f"SELECT at,edge,status,user_tag,account_tag,data,event_tag,{band} "
                                   "FROM large WHERE at>=? AND at<?", window))
        return since, cutoff, salt


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--app-dir", type=Path, required=True)
    parser.add_argument("--edge-log", type=Path, required=True)
    parser.add_argument("--since", type=datetime.fromisoformat, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--tcp-db", type=Path)
    parser.add_argument("--rebuild", action="store_true", help="Re-read retained logs and verify the entire previous window")
    parser.add_argument("--visitor-log", type=Path)
    parser.add_argument("--link-key", type=Path)
    args = parser.parse_args()
    if args.visitor_log and not args.link_key:
        parser.error("--visitor-log requires --link-key")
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
            since, cutoff, salt = carry_history(db, args.output, int(start.timestamp()), int(end.timestamp()),
                                                rebuild=args.rebuild)
            # Read both sides across the boundary, including audit events that
            # precede completion. Only publish records from the refreshed range.
            # The audit for the earliest retained ingress may predate the
            # retention boundary. build() applies cutoff to all published rows.
            read_from = datetime.fromtimestamp(cutoff - 3600, timezone.utc)
            app = records(args.app_dir.glob("sub2api*.log*"), read_from, end, True, errors, include_access=True)
            edge = edge_records(args.edge_log, read_from, end, errors)
            with read_listener(args.tcp_db) as listener:
                count = build(db, app, edge, salt, cutoff, listener)
            if sum(errors.values()) > max(5, count // 20) or (not count and errors):
                raise ValueError("excessive log parsing errors")
            verify_overlap(db, args.output, cutoff)
            try:
                observations.import_visitors(db, args.visitor_log, args.link_key)
            except (ValueError, OSError, TypeError, AttributeError):
                db.execute("DELETE FROM visitor_export")
                errors["visitor"] += 1
            import_listener(db, args.tcp_db, since, int(end.timestamp()))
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
