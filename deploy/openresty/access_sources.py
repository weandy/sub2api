"""Publish a local, IP-free network history from a private ingress log and the timing snapshot."""
import argparse
import hashlib
import hmac
import ipaddress
import json
import os
import re
import shutil
import sqlite3
import tempfile
from collections import Counter
from contextlib import closing
from datetime import datetime, timezone
from pathlib import Path

from source_geo import Lookup
from upload_summary import LARGE, ROUTES, records

DAY = 86400
SCHEMA = """
CREATE TABLE metadata(start INTEGER, until INTEGER, salt BLOB, parse_errors INTEGER);
CREATE TABLE sources(
 event BLOB PRIMARY KEY, at INTEGER, host TEXT, cdn TEXT, edge TEXT, peer_country TEXT,
 source TEXT, user_tag BLOB, exit_tag BLOB, country TEXT, province TEXT, city TEXT,
 isp TEXT, asn INTEGER, kind TEXT, version INTEGER, automation INTEGER, size TEXT,
 status INTEGER, read_ms INTEGER, kbps INTEGER, visible_ms INTEGER, received INTEGER, sent INTEGER);
CREATE INDEX source_time ON sources(at);
CREATE INDEX source_user ON sources(user_tag,at);
CREATE TABLE exits(day INTEGER, user_tag BLOB, exit_tag BLOB, cdn TEXT, country TEXT,
 isp TEXT, requests INTEGER, slow INTEGER);
CREATE TABLE regions(day INTEGER, host TEXT, cdn TEXT, country TEXT, province TEXT, isp TEXT,
 requests INTEGER, slow INTEGER, errors INTEGER);
CREATE TABLE daily(day INTEGER, host TEXT, cdn TEXT, requests INTEGER, received INTEGER, sent INTEGER);
"""


def address(value):
    try:
        addr = ipaddress.ip_address(value)
    except ValueError:
        return None
    if getattr(addr, "scope_id", None):
        return None
    addr = getattr(addr, "ipv4_mapped", None) or addr
    if addr.is_global and not addr.is_multicast and not addr.is_reserved:
        return addr


def timing(snapshot, salt, row):
    if not row.get("join_id") and row["ingress_id"].startswith("old:"):
        return None, None, None, None, False
    key = row.get("join_id") or "proxy:" + row["ingress_id"]
    tag = hmac.digest(salt, ("ingress:" + key).encode(), hashlib.sha256)
    args = tag, row["_at"], row["status"]
    data = snapshot.execute("""
        SELECT u.user_tag,u.read_ms,u.kbps,l.data,o.large
        FROM uploads u LEFT JOIN lifecycle l ON u.event_tag=l.event_tag AND u.at=l.at
        LEFT JOIN observations o ON u.event_tag=o.event_tag AND u.at=o.at
        WHERE u.event_tag=? AND u.at=? AND ?=200""", args).fetchone()
    if not data:
        return None, None, None, None, False
    user, ms, speed, raw, large = data
    life = json.loads(raw or "{}")
    visible = life.get("first_visible_output")
    if visible is None:
        visible = min((life[k] for k in ("first_tool", "first_text") if k in life), default=None)
    return user, ms, speed, visible, bool(large)


def ingest(db, snapshot, lookup, salt, row, legacy=False):
    cdn = row["cdn"]
    if cdn not in ("dooki", "cloudflare", "direct", "axisnow", "unknown"):
        cdn = "unknown"
    ip = address(row.get("client_ip"))
    if cdn not in ("cloudflare", "dooki", "direct") and not legacy:
        ip = None
    peer = address(row.get("peer_ip"))
    if not legacy and cdn == "direct" and ip != peer:
        ip = None
    source = "historical" if legacy else ("verified" if ip else "unknown")
    host = row["host"] if re.fullmatch("[a-z0-9.-]{1,253}", row["host"]) else ""
    edge = row.get("edge") or ""
    if cdn != "cloudflare" or not re.fullmatch("[A-Z]{3}", edge):
        edge = ""
    event = hmac.digest(salt, ("source:" + row["ingress_id"]).encode(), hashlib.sha256)
    client = hmac.digest(salt, b"exit:" + ip.packed, hashlib.sha256)[:12] if ip else None
    user, ms, speed, visible, large = timing(snapshot, salt, row)
    size = row.get("size")
    if size in LARGE or large:
        size = ">10MB"
    elif size not in ("0", "0-1MB", "1-5MB", "5-10MB"):
        size = "unknown"
    db.execute("""INSERT OR REPLACE INTO sources VALUES
        (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)""",
        (event, row["_at"], host, cdn, edge, lookup.locate(peer)[0], source, user, client,
         *lookup.locate(ip), row["automation"], size,
         row["status"], ms, speed, visible, row["received"], row["sent"]))


def backfill(db, snapshot, lookup, salt, directory, until):
    # Old main logs lack a request ID. Match only unique, exact pairs within
    # each vhost. XFF here is historical evidence, never an authenticated IP.
    for site in ("ai.shengqian.de", "api.shengqian.de"):
        perf = directory / site / "log/perf.log"
        if not perf.is_file():
            continue
        entries = {}
        with perf.open("rb") as stream:
            lines = [line for line in stream if line.endswith(b"\n")]
        for line in lines:
            p = json.loads(line)
            at = int(datetime.fromisoformat(p["time"]).timestamp())
            if not until - 30 * DAY <= at < until or p["endpoint"] not in ROUTES:
                continue
            key = (at, p["endpoint"], p["status"], int(p["response_bytes"]))
            entries[key] = None if key in entries else p
        matches = {}
        with perf.with_name("access.log").open("rb") as stream:
            for line_no, line in enumerate(stream):
                if b'"POST /' not in line or b'responses ' not in line:
                    continue
                try:
                    fields = line.decode(errors="replace").split('"')
                    route = fields[1].split()[1]
                    if route not in ROUTES:
                        continue
                    status, sent = map(int, fields[2].split())
                    stamp = fields[0].split("[")[1].split("]")[0]
                    at = int(datetime.strptime(stamp, "%d/%b/%Y:%H:%M:%S %z").timestamp())
                    key = (at, route, status, sent)
                    if not until - 30 * DAY <= at < until:
                        continue
                    item = fields[0].split()[0], fields[-2], fields[5]
                    if not entries.get(key):
                        # Only the site log is known, not the vhost alias or body size.
                        peer, ip, ua = item
                        row = dict(_at=at, host=site, cdn="unknown", peer_ip=peer, client_ip=ip,
                                   join_id="", ingress_id=f"old:{site}:{line_no}", status=status,
                                   sent=sent, received=0, size="unknown",
                                   automation=int(ua.lower().split("/")[0] in ("upstream-ops", "sub2api-route-check")))
                        ingest(db, snapshot, lookup, salt, row, legacy=True)
                        continue
                    matches[key] = None if key in matches else item
                except (ValueError, IndexError):
                    continue
        for key, match in matches.items():
            if not match:
                continue
            peer, ip, ua = match
            p = entries[key]
            pop = p.get("cf_pop", "-")
            n = str(p.get("content_length", ""))
            size = "unknown"
            if n.isdigit():
                size = next((label for limit, label in ((0, "0"), (1000000, "0-1MB"),
                            (5000000, "1-5MB"), (10000000, "5-10MB")) if int(n) <= limit), ">20MB")
            row = dict(_at=key[0], host=p.get("host") or perf.parents[1].name,
                       cdn="cloudflare" if re.fullmatch("[A-Z]{3}", pop) else "unknown",
                       edge=pop, peer_ip=peer, client_ip=ip, join_id=p["request_id"],
                       ingress_id=f"old:{site}:{key}", status=key[2], sent=key[3],
                       size=size,
                       received=int(p["request_bytes"]),
                       automation=int(ua.lower().split("/")[0] in ("upstream-ops", "sub2api-route-check")))
            ingest(db, snapshot, lookup, salt, row, legacy=True)


def expire(db, end):
    # Compact whole UTC days before deleting detail. These rollups contain
    # neither raw addresses nor request identifiers.
    day = end // DAY * DAY
    cutoff = day - 60 * DAY
    db.execute("""INSERT INTO exits SELECT at/86400*86400,user_tag,exit_tag,cdn,country,isp,
        count(*),sum(coalesce(read_ms>=30000,0)) FROM sources
        WHERE at<? AND user_tag IS NOT NULL AND exit_tag IS NOT NULL
        GROUP BY 1,2,3,4,5,6""", (cutoff,))
    db.execute("""INSERT INTO regions SELECT at/86400*86400,host,cdn,country,province,isp,
        count(*),sum(coalesce(read_ms>=30000,0)),sum(status!=200) FROM sources
        WHERE at<? GROUP BY 1,2,3,4,5,6""", (cutoff,))
    db.execute("""INSERT INTO daily SELECT at/86400*86400,host,cdn,count(*),sum(received),sum(sent)
        FROM sources WHERE at<? GROUP BY 1,2,3""", (cutoff,))
    db.execute("DELETE FROM sources WHERE at<?", (cutoff,))
    for table, days in (("exits", 90), ("regions", 180), ("daily", 365)):
        db.execute(f"DELETE FROM {table} WHERE day<?", (day - days * DAY,))


def publish(args, tmp):
    lookup = Lookup(args.geo)
    if args.output.exists():
        shutil.copyfile(args.output, tmp)
    with closing(sqlite3.connect(args.snapshot.as_uri() + "?mode=ro&immutable=1", uri=True)) as snapshot, \
            closing(sqlite3.connect(tmp)) as db, db:
        _, end, salt = snapshot.execute("SELECT start,until,salt FROM metadata").fetchone()
        if not args.output.exists():
            db.executescript(SCHEMA)
            if args.backfill:
                backfill(db, snapshot, lookup, salt, args.backfill, args.live_since)
            since = db.execute("SELECT min(at) FROM sources").fetchone()[0] or args.live_since
            last = args.live_since
        else:
            since, last, previous = db.execute("SELECT start,until,salt FROM metadata").fetchone()
            if salt != previous or end < last:
                raise ValueError("Timing snapshot identity or time regressed")
        if end < args.live_since:
            raise ValueError("Awaiting first timing snapshot")
        errors = Counter()
        start = max(args.live_since, last - 3600)
        logs = args.log.parent.glob(args.log.name + "*")
        rows = records(logs, datetime.fromtimestamp(start, timezone.utc),
                       datetime.fromtimestamp(end, timezone.utc), False, errors)
        for row in rows:
            if not re.fullmatch("[0-9a-f]{32}", row.get("ingress_id", "")):
                errors["ingress"] += 1
                continue
            ingest(db, snapshot, lookup, salt, row)
        if sum(errors.values()) > 5:
            raise ValueError("Excessive source log errors")
        expire(db, end)
        db.execute("DELETE FROM metadata")
        db.execute("INSERT INTO metadata VALUES(?,?,?,?)",
                   (max(since, end - 60 * DAY), end, salt, sum(errors.values())))
    owner = args.snapshot.stat()
    if os.geteuid() == 0:
        os.chown(tmp, owner.st_uid, owner.st_gid)
    os.replace(tmp, args.output)


def main():
    import fcntl
    parser = argparse.ArgumentParser()
    for name in ("log", "geo", "output", "snapshot", "backfill"):
        parser.add_argument("--" + name, type=Path, required=name != "backfill")
    parser.add_argument("--live-since", type=int, required=True)
    args = parser.parse_args()
    if not args.log.is_file():
        parser.error("missing source log")
    with args.output.with_suffix(".lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        with tempfile.NamedTemporaryFile(dir=args.output.parent, delete=False) as temp:
            path = Path(temp.name)
        try:
            publish(args, path)
        finally:
            path.unlink(missing_ok=True)


if __name__ == "__main__":
    main()
