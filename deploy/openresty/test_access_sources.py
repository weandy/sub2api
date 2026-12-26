import gzip
import ipaddress
import tempfile
from collections import Counter
from pathlib import Path
import sqlite3
import unittest
from unittest.mock import Mock

import access_sources as sources
import source_geo


class AccessSourcesTest(unittest.TestCase):
    def setUp(self):
        self.db = sqlite3.connect(":memory:")
        self.addCleanup(self.db.close)
        self.db.executescript(sources.SCHEMA)
        self.db.executescript("""
            CREATE TABLE uploads(event_tag,at,user_tag,read_ms,kbps);
            CREATE TABLE lifecycle(event_tag,at,data);
            CREATE TABLE observations(event_tag,at,large,session_tag);
        """)
        self.row = dict(_at=123, host="ai.example", cdn="dooki", peer_ip="1.1.1.1", client_ip="8.8.8.8",
                        ingress_id="a"*32, join_id="request", automation=0, size="1-5MB",
                        status=200, received=1345000, sent=4321)
        self.lookup = Mock()
        self.lookup.locate.return_value = ("US", "", "", "Example", 15169, "unknown", 4)

    def insert(self, **fields):
        sources.ingest(self.db, self.db, self.lookup, b"secret", {**self.row, **fields})

    def test_no_forged_or_ambiguous_address(self):
        for addr in ["10.1.2.3", "1.1.1.1,8.8.8.8", "fe80::1", "127.0.0.1", "", "ff02::1"]:
            self.assertIsNone(sources.address(addr))
        self.assertEqual(sources.address("::ffff:8.8.8.8"), ipaddress.ip_address("8.8.8.8"))
        for cdn in ("unknown", "axisnow", "direct"):
            self.insert(cdn=cdn)
            self.assertEqual(self.db.execute("SELECT source,exit_tag FROM sources").fetchone(), ("unknown", None))

    def test_reload_and_compaction(self):
        self.insert()
        token = sources.hmac.digest(b"secret", b"ingress:request", "sha256")
        self.db.execute("INSERT INTO uploads VALUES(?,123,'user',33000,81)", (token,))
        self.db.execute("""INSERT INTO lifecycle VALUES(?,123,'{"first_tool":36000}')""", (token,))
        self.insert()
        self.assertEqual(self.db.execute("SELECT count(*),source,kbps,visible_ms FROM sources").fetchone(),
                         (1, "verified", 81, 36000))
        self.assertNotIn("8.8.8.8", str(self.db.execute("SELECT * FROM sources").fetchall()))
        for days, counts in ((59, (1, 0, 0, 0)), (61, (0, 1, 1, 1)), (91, (0, 0, 1, 1)),
                             (181, (0, 0, 0, 1)), (366, (0, 0, 0, 0))):
            sources.expire(self.db, days * sources.DAY)
            self.assertEqual(tuple(self.db.execute("SELECT count(*) FROM " + table).fetchone()[0]
                                   for table in ("sources", "exits", "regions", "daily")), counts)

    def test_access_log_live_only_verified_and_stable_ids(self):
        import json
        from types import SimpleNamespace
        with tempfile.TemporaryDirectory() as base:
            folder = Path(base)
            args = SimpleNamespace(live_since=120, log=folder / "access.jsonl")
            private = folder / "private.sqlite"
            public = folder / "sources.sqlite"
            self.insert()
            self.insert(cdn="unknown", ingress_id="b"*32)
            sources.ingest(self.db, self.db, self.lookup, b"secret",
                           {**self.row, "ingress_id": "c"*32}, legacy=True)
            self.db.execute("INSERT INTO metadata VALUES(0,150,?,0)", (b"secret",))
            self.db.commit()
            dest = sqlite3.connect(public)
            self.db.backup(dest)
            dest.close()
            args.log.write_text("".join(json.dumps(dict(self.row, timestamp="1970-01-01T00:02:03Z",
                                                        ingress_id=k*32)) + "\n" for k in "abc"))
            for _ in range(2):
                sources.publish_access(args, public, private)
                log = sqlite3.connect(private)
                try:
                    self.assertEqual(log.execute("SELECT id,client_ip FROM entries ORDER BY id").fetchall(),
                                     [(1, "8.8.8.8"), (2, "")])
                finally:
                    log.close()
            args.log.write_text("")
            with self.assertRaises(ValueError):
                sources.publish_access(args, public, folder / "incomplete.sqlite")
            self.assertFalse((folder / "incomplete.sqlite").exists())

    def test_asn_and_classification(self):
        data = source_geo.ASN.pack(b"\x04\x08\x08\x08\0", b"\x04\x08\x08\x08\xff", 15169, b"Test")
        self.assertEqual(source_geo.network(data, b"\x08"*4), (15169, "Test"))
        self.assertEqual(source_geo.classify("", "CERNET"), "education")

    def test_missing_ingress_holds_watermark(self):
        with self.assertRaises(ValueError):
            sources.replay_start(1, 1000, 1001)
        self.assertEqual(sources.replay_start(1, 1500, 1000), 1000)
        self.db.executescript("CREATE TABLE traffic(at,requests); INSERT INTO traffic VALUES(123,1)")
        with self.assertRaises(ValueError):
            sources.verify_coverage(self.db, self.db, 100, 125)
        self.insert()
        sources.verify_coverage(self.db, self.db, 100, 125)
        with self.assertRaises(ValueError):
            self.insert(client_ip="9.9.9.9")

    def test_rotations_ambiguous_backfill_and_corrupt_lines(self):
        with tempfile.TemporaryDirectory() as base:
            log = Path(base) / "ai.shengqian.de/log"
            log.mkdir(parents=True)
            with gzip.open(log / "perf.log.2.gz", "wt") as f:
                f.write('bad line\n{"time":"1970-01-01T00:02:03+00:00","endpoint":"/responses","status":200,'
                        '"response_bytes":55,"request_bytes":100,"request_id":"abc"}\n')
            line = '1.1.1.1 - - [01/Jan/1970:00:02:03 +0000] "POST /responses HTTP/2.0" 200 55 "-" "Codex" "8.8.8.8"\n'
            (log / "access.log.1").write_text(line)
            (log / "access.log").write_text(line.replace("/responses ", "/responses?mode=stream "))
            errors = Counter()
            sources.backfill(self.db, self.db, self.lookup, b"salt", Path(base), 500, errors)
            self.assertEqual(errors["perf"], 1)
            self.assertEqual(self.db.execute("SELECT count(*),count(user_tag),sum(received) FROM sources").fetchone(),
                             (2, 0, 0))
