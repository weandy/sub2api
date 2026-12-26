"""Publish aggregate source data and a separate, restricted visitor IP log."""
import argparse
import gzip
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
 source TEXT, user_tag BLOB, session_tag BLOB, exit_tag BLOB, country TEXT, province TEXT, city TEXT,
 isp TEXT, asn INTEGER, kind TEXT, version INTEGER, automation INTEGER, size TEXT,
 status INTEGER, read_ms INTEGER, kbps INTEGER, visible_ms INTEGER, received INTEGER, sent INTEGER,
 category TEXT DEFAULT 'ai', responses INTEGER DEFAULT 1, method TEXT DEFAULT 'POST',
 path TEXT DEFAULT '/responses', duration_ms INTEGER);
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
        return None, None, None, None, None, False
    key = row.get("join_id") or "proxy:" + row["ingress_id"]
    tag = hmac.digest(salt, ("ingress:" + key).encode(), hashlib.sha256)
    args = tag, row["_at"], row["status"]
    data = snapshot.execute("""
        SELECT u.user_tag,o.session_tag,u.read_ms,u.kbps,l.data,o.large
        FROM uploads u LEFT JOIN lifecycle l ON u.event_tag=l.event_tag AND u.at=l.at
        LEFT JOIN observations o ON u.event_tag=o.event_tag AND u.at=o.at
        WHERE u.event_tag=? AND u.at=? AND ?=200""", args).fetchone()
    if not data:
        return None, None, None, None, None, False
    user, session, ms, speed, raw, large = data
    life = json.loads(raw or "{}")
    visible = life.get("first_visible_output")
    if visible is None:
        visible = min((life[k] for k in ("first_tool", "first_text") if k in life), default=None)
    return user, session, ms, speed, visible, bool(large)


DETAIL_COLUMNS = {
    "category": "TEXT DEFAULT 'ai'", "responses": "INTEGER DEFAULT 1",
    "method": "TEXT DEFAULT 'POST'", "path": "TEXT DEFAULT '/responses'", "duration_ms": "INTEGER",
}
REQUEST_ID = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}")
ROUTE = re.compile(r"/[a-zA-Z0-9_./:*-]{0,159}")


def migrate(db, table):
    existing = {r[1] for r in db.execute(f"PRAGMA main.table_info({table})")}
    columns = dict(DETAIL_COLUMNS)
    if table == "entries":
        columns.update(received="INTEGER DEFAULT 0", sent="INTEGER DEFAULT 0", user_id="INTEGER")
    for name, definition in columns.items():
        if name not in existing:
            db.execute(f"ALTER TABLE {table} ADD COLUMN {name} {definition}")
    if "category" not in existing:
        db.execute(f"UPDATE {table} SET category='system' WHERE automation=1")
        return True
    return False


def user_tag(salt, user):
    return hmac.digest(salt, f"user:{user}".encode(), "sha256")


def index_completions(index, directory, start, end):
    # A private, disposable SQLite database bounds memory even on the first migration.
    index.executescript("""
        CREATE TABLE completed(k PRIMARY KEY, at, status, method, route, uid, ambiguous DEFAULT 0);
        CREATE TABLE audited(k PRIMARY KEY, uid);
        CREATE TABLE matched(event PRIMARY KEY, uid);
        CREATE TABLE seen(k PRIMARY KEY, event);
    """)
    if not directory:
        return
    events = records(directory.glob("sub2api*.log*"), datetime.fromtimestamp(start - 5, timezone.utc),
                     datetime.fromtimestamp(end + 5, timezone.utc), True, Counter(), include_access=True)
    for event in events:
        key = event.get("request_id")
        if not isinstance(key, str) or not REQUEST_ID.fullmatch(key):
            continue
        if event.get("component") == "http.access" and "completed_at" in event and "errors" not in event:
            ingress = event.get("access_ingress_id", "")
            trusted = isinstance(ingress, str) and re.fullmatch("[0-9a-f]{32}", ingress)
            # Old UUIDs can only corroborate the existing timed user, never assign a new one.
            index.execute("""INSERT INTO completed(k,at,status,method,route,uid) VALUES(?,?,?,?,?,?)
                ON CONFLICT(k) DO UPDATE SET ambiguous=1""",
                (ingress if trusted else key, event["_at"], event.get("status_code"), event.get("method"),
                 event.get("route_template"), event.get("authenticated_user_id") if trusted else None))
        elif event.get("stage") == "http" and "user_id" in event:
            index.execute("""INSERT INTO audited VALUES(?,?)
                ON CONFLICT(k) DO UPDATE SET uid=NULL""", (key, event["user_id"]))


def access_details(row, salt, timed_user, match, audit):
    responses = row.get("responses", 1)
    method = row.get("method", "POST")
    path = row.get("path", "/responses")
    category = "system" if row["automation"] else row.get("category", "ai")
    if category not in ("ai", "user", "admin", "system") or responses not in (0, 1):
        raise ValueError("Invalid ingress classification")
    if not ROUTE.fullmatch(path) or not re.fullmatch("[A-Z]{1,10}", method):
        raise ValueError("Invalid ingress route")
    seconds = row.get("request_s", "")
    duration = round(float(seconds) * 1000) if re.fullmatch(r"[0-9]{1,10}[.][0-9]{1,3}", seconds) else None
    uid = None
    if match:
        at, status, verb, route, authenticated = match
        if abs(at - row["_at"]) <= 5 and status == row["status"] and verb == method:
            if route and ROUTE.fullmatch(route):
                path = route
            candidate = authenticated
            # Older completions lacked an identity. Only corroborate a pre-existing successful timing join.
            if candidate is None and timed_user and status == 200:
                candidate = audit
            if type(candidate) is int and 0 < candidate < 2**63:
                if timed_user is None or user_tag(salt, candidate) == timed_user:
                    uid = candidate
    return uid, (category, responses, method, path, duration)


def ingest(db, snapshot, lookup, salt, row, legacy=False, match=None, audit=None):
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
    user = session = ms = speed = visible = None
    large = False
    if row.get("responses", 1):
        user, session, ms, speed, visible, large = timing(snapshot, salt, row)
    if "responses" in row:
        # Never attribute a new request via the timing feed's upstream response header.
        user = None
    uid, details = access_details(row, salt, user, match, audit)
    if uid is not None:
        user = user_tag(salt, uid)
    size = row.get("size")
    if size in LARGE or size == ">10MB" or large:
        size = ">10MB"
    elif size not in ("0", "0-1MB", "1-5MB", "5-10MB"):
        size = "unknown"
    previous = db.execute("""SELECT at,source,user_tag,session_tag,exit_tag,read_ms,kbps,visible_ms,
        host,cdn,status,automation,received,sent,category,responses,method,path FROM sources WHERE event=?""", (event,)).fetchone()
    if previous:
        # Rotation can hide a previous completion during replay. Preserve verified associations.
        if ("responses" in row and match and previous[2] is not None and previous[2] != user):
            db.execute("INSERT OR IGNORE INTO withheld VALUES(?,?)", (event, row["_at"]))
            user = uid = None
        if user is None:
            user = previous[2]
        if match is None:
            details = (*details[:3], previous[-1], details[4])
        current = (row["_at"], source, user, session, client, ms, speed, visible, host, cdn,
                   row["status"], row["automation"], row["received"], row["sent"], *details[:3])
        if any(old is not None and old != new for old, new in zip(previous, current)):
            raise ValueError("Source identity or timing regressed")
    db.execute("""INSERT OR REPLACE INTO sources VALUES
        (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)""",
        (event, row["_at"], host, cdn, edge, lookup.locate(peer)[0], source, user, session, client,
         *lookup.locate(ip), row["automation"], size,
         row["status"], ms, speed, visible, row["received"], row["sent"], *details))
    return event, uid


def historical_lines(path, since):
    for file in sorted(path.parent.glob(path.name + "*")):
        if not re.fullmatch(re.escape(path.name) + r"(?:[.-]\d+)?(?:\.gz)?", file.name):
            continue
        if file.stat().st_mtime < since:
            continue
        with (gzip.open if file.suffix == ".gz" else open)(file, "rb") as stream:
            for line in stream:
                if line.endswith(b"\n"):
                    yield line


def size_label(length):
    n = str(length)
    if not n.isdigit():
        return "unknown"
    for limit, label in ((0, "0"), (1000000, "0-1MB"), (5000000, "1-5MB"), (10000000, "5-10MB")):
        if int(n) <= limit:
            return label
    return ">10MB"


def backfill(db, snapshot, lookup, salt, directory, until, errors):
    # Keep joins on disk, not in RAM. A collision loses attribution only.
    since = until - 30 * DAY
    db.executescript("""
        CREATE TEMP TABLE perf(site,at,route,status,sent,host,pop,rid,size,received);
        CREATE TEMP TABLE main(site,at,route,status,sent,peer,ip,automation);
    """)
    for site in ("ai.shengqian.de", "api.shengqian.de"):
        log = directory / site / "log"
        for line in historical_lines(log / "perf.log", since):
            try:
                p = json.loads(line)
                at = int(datetime.fromisoformat(p["time"]).timestamp())
                if not since <= at < until or p["endpoint"] not in ROUTES:
                    continue
                db.execute("INSERT INTO perf VALUES (?,?,?,?,?,?,?,?,?,?)",
                           (site, at, p["endpoint"], int(p["status"]), int(p["response_bytes"]),
                            str(p.get("host") or site), str(p.get("cf_pop") or ""),
                            str(p["request_id"]), size_label(p.get("content_length")), int(p["request_bytes"])))
            except (KeyError, ValueError, TypeError, OverflowError):
                errors["perf"] += 1
        for line in historical_lines(log / "access.log", since):
            if b'"POST /' not in line or b"responses" not in line:
                continue
            try:
                fields = line.decode(errors="replace").split('"')
                route = fields[1].split()[1].partition("?")[0]
                if route not in ROUTES:
                    continue
                status, sent = map(int, fields[2].split())
                stamp = fields[0].split("[")[1].split("]")[0]
                at = int(datetime.strptime(stamp, "%d/%b/%Y:%H:%M:%S %z").timestamp())
                if since <= at < until:
                    agent = fields[5].lower().split("/")[0]
                    db.execute("INSERT INTO main VALUES (?,?,?,?,?,?,?,?)",
                               (site, at, route, status, sent, fields[0].split()[0], fields[-2],
                                int(agent in ("upstream-ops", "sub2api-route-check", "s2-path-verify", "s2-upload-check"))))
            except (ValueError, IndexError):
                errors["access"] += 1
    pairs = db.execute("""
        WITH p AS (SELECT * FROM perf GROUP BY site,at,route,status,sent HAVING count(*)=1),
        m AS (SELECT rowid AS seq,*,count(*) OVER (PARTITION BY site,at,route,status,sent) n FROM main)
        SELECT m.seq,m.at,m.site,m.status,m.sent,m.peer,m.ip,m.automation,
               p.host,p.pop,p.rid,p.size,p.received FROM m LEFT JOIN p
        ON m.n=1 AND (p.site,p.at,p.route,p.status,p.sent)=(m.site,m.at,m.route,m.status,m.sent)
    """)
    for seq, at, site, status, sent, peer, ip, automation, host, pop, rid, size, received in pairs:
        row = dict(_at=at, host=host or site, status=status, sent=sent, peer_ip=peer, client_ip=ip,
                   automation=automation, join_id=rid or "", ingress_id=f"old:{seq}", edge=pop,
                   cdn="cloudflare" if re.fullmatch("[A-Z]{3}", pop or "") else "unknown",
                   size=size or "unknown", received=received or 0)
        ingest(db, snapshot, lookup, salt, row, legacy=True)
    db.execute("DROP TABLE temp.main")
    db.execute("DROP TABLE temp.perf")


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


def replay_start(live_since, last, timing_start):
    if last < timing_start:
        raise ValueError("Missing timing history before last watermark; restore snapshot or explicitly rebaseline")
    # Never re-read rows whose timing joins have already expired.
    return max(live_since, timing_start, last - 3600)


def verify_coverage(db, snapshot, start, end):
    expected = snapshot.execute("""SELECT at,sum(requests) FROM traffic
        WHERE at>=? AND at<? GROUP BY at ORDER BY at""", (start, end))
    actual = db.execute("""SELECT at,count(*) FROM sources
        WHERE responses=1 AND at>=? AND at<? GROUP BY at ORDER BY at""", (start, end))
    from itertools import zip_longest
    if any(a != b for a, b in zip_longest(expected, actual)):
        raise ValueError("Incomplete ingress coverage; keeping previous watermark")


def remove_history(db, live_since):
    db.execute("DELETE FROM sources WHERE source='historical' OR at<?", (live_since,))
    # Old rollups cannot distinguish historical rows on the first partial UTC day.
    for table in ("exits", "regions", "daily"):
        db.execute(f"DELETE FROM {table} WHERE day<?", (live_since,))


def build_sources(args, tmp, index):
    lookup = Lookup(args.geo)
    if args.output.exists():
        shutil.copyfile(args.output, tmp)
    with closing(sqlite3.connect(args.snapshot.as_uri() + "?mode=ro&immutable=1", uri=True)) as snapshot, \
            closing(sqlite3.connect(tmp)) as db, db:
        db.execute("PRAGMA secure_delete=ON")
        db.execute("PRAGMA temp_store=FILE")
        timing_start, end, salt = snapshot.execute("SELECT start,until,salt FROM metadata").fetchone()
        errors = Counter()
        if not args.output.exists():
            db.executescript(SCHEMA)
            if args.backfill:
                backfill(db, snapshot, lookup, salt, args.backfill, args.live_since, errors)
            since = db.execute("SELECT min(at) FROM sources").fetchone()[0] or args.live_since
            last = args.live_since
        else:
            since, last, previous = db.execute("SELECT start,until,salt FROM metadata").fetchone()
            if salt != previous or end < last:
                raise ValueError("Timing snapshot identity or time regressed")
        migrated = migrate(db, "sources")
        db.execute("CREATE TABLE IF NOT EXISTS live_baseline(since INTEGER)")
        if args.backfill:
            db.execute("DELETE FROM live_baseline")
        elif not db.execute("SELECT 1 FROM live_baseline WHERE since=?", (args.live_since,)).fetchone():
            remove_history(db, args.live_since)
            since = max(since, args.live_since)
            db.execute("DELETE FROM live_baseline")
            db.execute("INSERT INTO live_baseline VALUES(?)", (args.live_since,))
        db.execute("CREATE INDEX IF NOT EXISTS source_host ON sources(host,at)")
        db.execute("CREATE TABLE IF NOT EXISTS publication(generation BLOB)")
        db.execute("DELETE FROM publication")
        db.execute("INSERT INTO publication VALUES(randomblob(16))")
        if end < args.live_since:
            raise ValueError("Awaiting first timing snapshot")
        start = replay_start(args.live_since, last, timing_start)
        if migrated:
            start = max(args.live_since, timing_start, last - DAY)
        index_completions(index, getattr(args, "app_dir", None), start, end)
        db.execute("CREATE TABLE IF NOT EXISTS withheld(event BLOB PRIMARY KEY, at INTEGER)")
        db.execute("DELETE FROM withheld WHERE at<?", (end - 61 * DAY,))
        db.execute("CREATE TEMP TABLE prior(event BLOB PRIMARY KEY)")
        db.execute("INSERT INTO prior SELECT event FROM sources WHERE responses=0 AND at>=? AND at<?", (start, last))
        logs = args.log.parent.glob(args.log.name + "*")
        rows = records(logs, datetime.fromtimestamp(start, timezone.utc),
                       datetime.fromtimestamp(end, timezone.utc), False, errors)
        for row in rows:
            ingress = row.get("ingress_id", "")
            if not re.fullmatch("[0-9a-f]{32}", ingress):
                errors["ingress"] += 1
                continue
            # Use only the trusted ingress on the new feed, even if an upstream rewrites X-Request-ID.
            legacy = "responses" not in row
            key = ingress
            if legacy and not index.execute("SELECT 1 FROM completed WHERE k=?", (ingress,)).fetchone():
                key = row.get("join_id")
            linked = index.execute("""SELECT c.at,c.status,c.method,c.route,c.uid,c.ambiguous,a.uid
                FROM completed c LEFT JOIN audited a USING(k) WHERE c.k=?""", (key,)).fetchone()
            match = linked[:5] if linked and not linked[5] else None
            audit = linked[6] if linked and legacy else None
            event, uid = ingest(db, snapshot, lookup, salt, row, match=match, audit=audit)
            db.execute("DELETE FROM prior WHERE event=?", (event,))
            if not key:
                continue
            prior = index.execute("SELECT event FROM seen WHERE k=?", (key,)).fetchone()
            if prior or (linked and linked[5]):
                for token in {event, prior[0] if prior else event}:
                    db.execute("INSERT OR IGNORE INTO withheld VALUES(?,?)", (token, row["_at"]))
            else:
                index.execute("INSERT INTO seen VALUES(?,?)", (key, event))
            if uid is not None:
                index.execute("INSERT OR REPLACE INTO matched VALUES(?,?)", (event, uid))
        if db.execute("SELECT 1 FROM prior LIMIT 1").fetchone():
            raise ValueError("Incomplete site log during replay")
        # A confirmed collision must stay unlinked after one of the conflicting logs rotates away.
        db.execute("UPDATE sources SET user_tag=NULL WHERE event IN (SELECT event FROM withheld)")
        verify_coverage(db, snapshot, start, end)
        if sum(errors.values()) > 5:
            raise ValueError("Excessive source log errors")
        expire(db, end)
        db.execute("DELETE FROM metadata")
        db.execute("INSERT INTO metadata VALUES(?,?,?,?)",
                   (max(since, end - 60 * DAY), end, salt, sum(errors.values())))
    owner = args.snapshot.stat()
    tmp.chmod(0o600)
    if hasattr(os, "geteuid") and os.geteuid() == 0:
        os.chown(tmp, owner.st_uid, owner.st_gid)


def build_access(args, source, output, path, index):
    """Build a separate 30-day, permission-gated log from live ingress only."""
    with closing(sqlite3.connect(source.as_uri() + "?mode=ro&immutable=1", uri=True)) as db:
        since, end, salt, _ = db.execute("SELECT * FROM metadata").fetchone()
    start = max(since, args.live_since, end - 30 * DAY)
    owner = source.stat()
    if output.exists():
        shutil.copyfile(output, path)
    with closing(sqlite3.connect(path, uri=True)) as log, log:
        log.execute("PRAGMA secure_delete=ON")
        log.execute("ATTACH DATABASE ? AS live", (source.as_uri() + "?mode=ro&immutable=1",))
        log.executescript("""
            CREATE TABLE IF NOT EXISTS main.metadata(start INTEGER, until INTEGER, salt BLOB, parse_errors INTEGER);
            CREATE TABLE IF NOT EXISTS log_identity(epoch TEXT);
            INSERT INTO log_identity SELECT lower(hex(randomblob(16))) WHERE NOT EXISTS (SELECT 1 FROM log_identity);
            CREATE TABLE IF NOT EXISTS entries(
                id INTEGER PRIMARY KEY, event BLOB UNIQUE, at INTEGER, host TEXT, cdn TEXT,
                client_ip TEXT, country TEXT, province TEXT, city TEXT, isp TEXT, asn INTEGER,
                automation INTEGER, size TEXT, status INTEGER, read_ms INTEGER, visible_ms INTEGER);
            CREATE INDEX IF NOT EXISTS access_time ON entries(at,id);
            CREATE INDEX IF NOT EXISTS access_host ON entries(host,at,id);
        """)
        migrated = migrate(log, "entries")
        log.execute("CREATE INDEX IF NOT EXISTS access_ip ON entries(client_ip,at)")
        log.execute("CREATE INDEX IF NOT EXISTS access_user ON entries(user_id,at) WHERE user_id IS NOT NULL")
        log.execute("CREATE INDEX IF NOT EXISTS access_category ON entries(category,at)")
        log.execute("CREATE TABLE IF NOT EXISTS main.publication(generation BLOB)")
        log.execute("DELETE FROM main.publication")
        log.execute("INSERT INTO main.publication SELECT generation FROM live.publication")
        prev = log.execute("SELECT until,salt FROM main.metadata").fetchone()
        if prev and (prev[0] > end or prev[1] != salt):
            raise ValueError("Access log identity or time regressed")
        replay = max(start, prev[0] - 3600) if prev else start
        if migrated:
            replay = start
        log.execute("DELETE FROM entries WHERE at<?", (start,))
        errors = Counter()
        rows = records(args.log.parent.glob(args.log.name + "*"),
                       datetime.fromtimestamp(replay, timezone.utc),
                       datetime.fromtimestamp(end, timezone.utc), False, errors)
        for row in rows:
            ingress = row.get("ingress_id", "")
            if not re.fullmatch("[0-9a-f]{32}", ingress):
                continue
            event = hmac.digest(salt, ("source:" + ingress).encode(), "sha256")
            ip = address(row.get("client_ip"))
            tag = hmac.digest(salt, b"exit:" + ip.packed, "sha256")[:12] if ip else None
            # Never promote an unverified header or a mismatched replay to a visitor IP.
            written = log.execute("""INSERT INTO entries(event,at,host,cdn,client_ip,country,province,city,
                isp,asn,automation,size,status,read_ms,visible_ms)
                SELECT event,at,host,cdn,CASE WHEN source='verified' AND exit_tag=? THEN ? ELSE '' END,
                country,province,city,isp,asn,automation,size,status,read_ms,visible_ms
                FROM live.sources WHERE event=? AND at=? AND source!='historical'
                ON CONFLICT(event) DO UPDATE SET read_ms=excluded.read_ms,visible_ms=excluded.visible_ms,
                size=excluded.size,country=excluded.country,province=excluded.province,
                city=excluded.city,isp=excluded.isp,asn=excluded.asn
                WHERE entries.client_ip=excluded.client_ip AND entries.at=excluded.at
                AND entries.host=excluded.host AND entries.cdn=excluded.cdn
                AND entries.status=excluded.status AND entries.automation=excluded.automation""",
                (tag, str(ip) if ip else "", event, row["_at"]))
            if not written.rowcount and log.execute(
                    "SELECT 1 FROM entries WHERE event=?", (event,)).fetchone():
                raise ValueError("Access log identity changed")
        # A rotation between scans can hide an existing row from the second pass.
        # Refresh derived fields from the validated source snapshot even in that case.
        log.execute("""UPDATE entries AS e SET
            (country,province,city,isp,asn,read_ms,visible_ms,size,category,responses,method,path,duration_ms,received,sent)=
            (s.country,s.province,s.city,s.isp,s.asn,s.read_ms,s.visible_ms,s.size,
             s.category,s.responses,s.method,s.path,s.duration_ms,s.received,s.sent)
            FROM live.sources AS s WHERE e.event=s.event AND s.at>=? AND s.at<?""", (replay, end))
        log.execute("UPDATE entries SET user_id=NULL WHERE event IN (SELECT event FROM live.withheld)")
        for event, uid in index.execute("SELECT event,uid FROM matched"):
            if log.execute("SELECT 1 FROM live.withheld WHERE event=?", (event,)).fetchone():
                continue
            if not log.execute("""UPDATE entries SET user_id=? WHERE event=? AND (user_id IS NULL OR user_id=?)
                    AND EXISTS (SELECT 1 FROM live.sources WHERE event=? AND user_tag=?)""",
                    (uid, event, uid, event, user_tag(salt, uid))).rowcount:
                raise ValueError("Private access identity mismatch")
        missing = log.execute("""SELECT 1 FROM live.sources s LEFT JOIN entries e ON s.event=e.event
            WHERE s.at>=? AND s.at<? AND s.source!='historical'
            AND (e.id IS NULL OR (s.source='verified')!=(e.client_ip!='') OR
                 (s.at,s.host,s.cdn,s.status,s.automation,s.country,s.province,s.city,s.isp,s.asn,
                  s.read_ms,s.visible_ms,s.size) IS NOT
                 (e.at,e.host,e.cdn,e.status,e.automation,e.country,e.province,e.city,e.isp,e.asn,
                  e.read_ms,e.visible_ms,e.size)) LIMIT 1""", (replay, end)).fetchone()
        if missing:
            raise ValueError("Missing private access entries")
        log.execute("DELETE FROM main.metadata")
        log.execute("INSERT INTO main.metadata VALUES(?,?,?,?)", (start, end, salt, sum(errors.values())))
    path.chmod(0o600)
    if hasattr(os, "geteuid") and os.geteuid() == 0:
        os.chown(path, owner.st_uid, owner.st_gid)


def publish(args):
    paths = [args.output, args.snapshot]
    if args.access_log:
        paths.append(args.access_log)
    if len({p.resolve() for p in paths}) != len(paths):
        raise ValueError("Snapshot paths must be distinct")
    with tempfile.TemporaryDirectory(dir=args.output.parent) as staging, closing(sqlite3.connect("")) as index:
        source = Path(staging) / "sources.sqlite"
        build_sources(args, source, index)
        if not args.access_log:
            os.replace(source, args.output)
            return
        with tempfile.TemporaryDirectory(dir=args.access_log.parent) as private:
            log = Path(private) / "access.sqlite"
            build_access(args, source, args.access_log, log, index)
            # Finish validation first. Preserve the previous inode until both
            # renames succeed. Readers also check generation after a hard stop.
            previous = Path(staging) / "previous.sqlite"
            if args.output.exists():
                os.link(args.output, previous)
            os.replace(source, args.output)
            try:
                os.replace(log, args.access_log)
            except BaseException:
                if previous.exists():
                    os.replace(previous, args.output)
                else:
                    args.output.unlink()
                raise


def main():
    import fcntl
    parser = argparse.ArgumentParser()
    for name in ("log", "geo", "output", "snapshot", "backfill"):
        parser.add_argument("--" + name, type=Path, required=name != "backfill")
    parser.add_argument("--app-dir", type=Path)
    parser.add_argument("--access-log", type=Path)
    parser.add_argument("--live-since", type=int, required=True)
    args = parser.parse_args()
    if not args.log.is_file():
        parser.error("missing source log")
    with args.output.with_suffix(".lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        publish(args)


if __name__ == "__main__":
    main()
