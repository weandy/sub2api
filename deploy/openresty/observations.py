"""Allowlisted visitor metadata and per-turn measurements for Ops."""
import hashlib
import hmac
import json
import re

HTTP = ("HTTP/1.0", "HTTP/1.1", "HTTP/2", "HTTP/3")
TLS = ("TLSv1.2", "TLSv1.3")
SCHEMA = """
CREATE TABLE observations (
 at INTEGER, event_tag BLOB PRIMARY KEY, cdn TEXT, node TEXT, visitor_http TEXT, visitor_tls TEXT,
 edge_tag TEXT, large INTEGER, session_tag BLOB, bytes INTEGER, delta INTEGER, tool_bytes INTEGER,
 tool_delta INTEGER, repeated INTEGER, cache_bp INTEGER, previous_bp INTEGER,
 account_changed INTEGER, model_changed INTEGER, route_changed INTEGER, tools_changed INTEGER, response_model_changed INTEGER);
CREATE INDEX observations_time ON observations(at);
CREATE TABLE visitor_export (edge_tag TEXT PRIMARY KEY, protocol TEXT, tls TEXT);
"""


def allowed(value, choices):
    return value if value in choices else "unknown"


def ingress(event):
    if "cdn" not in event:
        return None
    cdn = allowed(event["cdn"], ("cloudflare", "dooki", "axisnow", "direct"))
    node, edge, http, tls = "", "", "unknown", "unknown"
    path = event.get("peer_path")
    if path == "cloudflare" and cdn == "cloudflare":
        if re.fullmatch("[A-Z]{3}", event.get("edge") or ""):
            node = event["edge"]
        http = allowed(event.get("visitor_http"), HTTP)
        tls = allowed(event.get("visitor_tls"), TLS)
    elif path in ("unverified", "direct", "proxy") and cdn in ("dooki", "axisnow"):
        if re.fullmatch("[a-f0-9]{8}", event.get("node_tag") or ""):
            node = event["node_tag"]
        if cdn == "dooki" and re.fullmatch("[a-f0-9]{32}", event.get("edge_tag") or ""):
            edge = event["edge_tag"]
    elif path != "direct" or cdn != "direct":
        cdn = "unknown"
    return cdn, node, http, tls, edge


def session(event, salt):
    source = event.get("diagnostics") or event.get("lifecycle") or {}
    turn = source.get("session")
    if (event.get("single_send_account_verified") is not True or event.get("status") != 200
            or source.get("sends") != 1 or not isinstance(turn, dict)
            or not re.fullmatch("[a-f0-9]{24}", turn.get("tag") or "")):
        return None

    def number(key, low=0, high=2**31-1):
        value = turn.get(key)
        if type(value) is int and low <= value <= high:
            return value

    def changed(key):
        value = turn.get(key + "_changed")
        if type(value) is bool:
            return value

    size = number("bytes", 1)
    if size is None:
        return None
    token = hmac.digest(salt, ("session:" + turn["tag"]).encode(), hashlib.sha256)
    return (token, size, number("delta", -2**31), number("tool_bytes", 0, size),
            number("tool_delta", -2**31), number("repeated_bytes", 0, size),
            number("cache_bp", 0, 10000), number("previous_cache_bp", 0, 10000),
            changed("account"), changed("model"), changed("route"), changed("tools"), changed("response_model"))


def import_visitors(db, source, keyfile):
    """Optional operator-exported Dooki NDJSON, matched by unique edge IDs only."""
    if not source or not source.exists():
        return
    key = keyfile.read_bytes()
    if len(key) != 32:
        raise ValueError("invalid link key")
    with source.open(encoding="utf-8") as stream:
        for line in stream:
            row = json.loads(line)
            rid = row.get("request_id")
            if not isinstance(rid, str) or not re.fullmatch("[A-Za-z0-9_-]{8,128}", rid):
                continue
            edge = hmac.digest(key, ("dooki:" + rid).encode(), hashlib.sha1)[:16].hex()
            protocol = {"HTTP/2.0": "HTTP/2", "HTTP/3.0": "HTTP/3"}.get(row.get("protocol"), row.get("protocol"))
            db.execute("""INSERT INTO visitor_export VALUES (?,?,?)
                          ON CONFLICT(edge_tag) DO UPDATE SET protocol='unknown',tls='unknown'
                          WHERE protocol!=excluded.protocol OR tls!=excluded.tls""",
                       (edge, allowed(protocol, HTTP), allowed(row.get("tls"), TLS)))
    db.execute("""DELETE FROM visitor_export WHERE edge_tag NOT IN
                  (SELECT edge_tag FROM observations WHERE cdn='dooki' AND edge_tag!=''
                   GROUP BY edge_tag HAVING count(*)=1)""")
