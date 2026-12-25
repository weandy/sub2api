"""Assemble bounded, numeric upload observations from two independent clocks on one host."""
import hmac
import json
import re
import sqlite3
from contextlib import contextmanager


def link_tags(value, path, salt):
    if not isinstance(value, str):
        return None
    match = re.fullmatch(r"([0-9a-f]{32}):([0-9a-f]{32}):([0-9a-f]{32})?", value)
    if not match:
        return None
    peer, connection, exit_tag = match.groups()
    exit_key = None
    if exit_tag and path in ("direct", "cloudflare"):
        exit_key = hmac.digest(salt, ("exit:" + exit_tag).encode(), "sha256")
    return bytes.fromhex(peer), hmac.digest(salt, ("conn:" + connection).encode(), "sha256"), exit_key


def numeric(n):
    return type(n) is int and 0 <= n < 2**63


def timeline(diag):
    progress = diag.get("body_progress") or {}
    start = progress.get("read_start_unix_ms")
    length = diag.get("durations_ms", {}).get("body_read")
    count = progress.get("body_stall_1s_count")
    events = progress.get("stalls", [])
    if (not all(map(numeric, (start, length, count))) or not start or start + length >= 2**63
            or not isinstance(events, list) or len(events) != min(32, count)):
        return None
    stalls = []
    prior_end = prior_bytes = 0
    for event in events:
        if not isinstance(event, dict):
            return None
        point = {k: event[k] for k in ("offset_ms", "duration_ms", "at_bytes", "before_kBps", "after_kBps")
                 if numeric(event.get(k))}
        offset, duration, position = (point.get(k, -1) for k in ("offset_ms", "duration_ms", "at_bytes"))
        if offset < prior_end or duration < 1000 or offset + duration > length or position <= prior_bytes:
            return None
        if stalls:
            point["period_ms"] = offset - stalls[-1]["offset_ms"]
        stalls.append(point)
        prior_end, prior_bytes = offset + duration, position
    return dict(start=start, length=length, stalls=stalls, omitted=count-len(stalls),
                durations_near_5s=sum(4500 <= p["duration_ms"] <= 5500 for p in stalls),
                periods_near_5s=sum(4500 <= p.get("period_ms", 0) <= 5500 for p in stalls))


def summarize(points):
    if not points:
        return None
    result = dict(samples=len(points), queue_max=max(p[4] for p in points),
                  allocated_max=max(p[5] for p in points), capacity_max=max(p[6] for p in points),
                  rtt_min_us=min(p[7] for p in points), rtt_max_us=max(p[7] for p in points),
                  variation_max_us=max(p[8] for p in points), covered_ms=0)
    for before, after in zip(points, points[1:]):
        dt = after[0] - before[0]
        if dt > 1500 or after[0] <= before[1]:
            continue
        result["covered_ms"] += dt
        for name, i in (("received", 3), ("retrans_out", 9), ("ooo_in", 10)):
            result[name] = result.get(name, 0) + after[i] - before[i]
    return result


def correlate(listener, peer, detail, token=None, ingress_end=None):
    start = detail.pop("start")
    end = start + detail.pop("length")
    if ingress_end is not None:
        # The access-log timestamp is rounded down to whole seconds. On an
        # early disconnect never use points after the ingress went away.
        end = min(end, ingress_end * 1000)
    detail["coverage"] = "unavailable"
    if not peer or listener is None:
        return
    # Require the complete ss invocation inside the observed read window.
    # Never attribute data across port reuse, resets, or long sample gaps.
    try:
        rows = listener.execute("""SELECT start_ms,end_ms,instance,received,queue,allocated,capacity,
            rtt_us,variation_us,retrans,ooo FROM socket_samples
            WHERE peer=? AND start_ms>? AND start_ms<=? AND end_ms<=? ORDER BY start_ms LIMIT 10801""",
                                (peer, start, end, end)).fetchall()
    except sqlite3.DatabaseError:
        return
    if not rows:
        detail["coverage"] = "no_sample"
        return
    if (len(rows) > 10800 or any(not isinstance(p[2], bytes) or p[2] != rows[0][2] or not all(map(numeric, (*p[:2], *p[3:])))
                                or not 0 <= p[1]-p[0] <= 250 for p in rows)
            or any(b[i] < a[i] for a, b in zip(rows, rows[1:]) for i in (3, 9, 10))):
        detail["coverage"] = "ambiguous"
        return
    detail["tcp"] = summarize(rows)
    if token:
        # Compare across refreshes without retaining a reusable instance ID.
        detail["instance_check"] = hmac.digest(token, rows[0][2], "sha256").hex()
    detail["coverage"] = "sampled" if detail["tcp"]["covered_ms"] else "point_only"
    for stall in detail["stalls"]:
        left = start + stall["offset_ms"]
        right = left + stall["duration_ms"]
        tcp = summarize([p for p in rows if left < p[0] and p[1] <= right])
        if tcp:
            stall["tcp"] = tcp


def merge_detail(previous, current):
    old, new = json.loads(previous), json.loads(current)
    if old["coverage"] == "ambiguous":
        return previous
    if new["coverage"] == "ambiguous":
        return current
    if ("instance_check" in old and "instance_check" in new and
            old["instance_check"] != new["instance_check"]):
        new["coverage"] = "ambiguous"
        new.pop("instance_check")
        new.pop("tcp", None)
        for stall in new["stalls"]:
            stall.pop("tcp", None)
        return json.dumps(new, separators=(",", ":"))
    def quality(d):
        tcp = d.get("tcp", {})
        return tcp.get("covered_ms", 0), tcp.get("samples", 0)
    return previous if quality(old) > quality(new) else current


@contextmanager
def read_listener(source):
    db = listener = None
    if source:
        try:
            db = sqlite3.connect(source.resolve().as_uri() + "?mode=ro", uri=True, timeout=1)
            db.execute("PRAGMA trusted_schema=OFF")
            if db.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name='socket_samples'").fetchone():
                listener = db
        except (OSError, sqlite3.DatabaseError):
            pass
    try:
        yield listener
    finally:
        if db is not None:
            db.close()


def insert_link(db, listener, token, at, tags, diag, network):
    peer, connection, exit_key = tags or (None, None, None)
    detail = timeline(diag) if diag else None
    if detail:
        detail.update(shared_possible=network[1] == "HTTP/2.0", path=network[0], reuse=network[4])
        correlate(listener, peer, detail, token, at)
    if tags or detail:
        db.execute("INSERT INTO upload_links VALUES (?,?,?,?,?)",
                   (at, token, connection, exit_key, json.dumps(detail, separators=(",", ":")) if detail else None))
