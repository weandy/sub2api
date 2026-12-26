import gzip
import ipaddress
import tempfile
from collections import Counter
from pathlib import Path
import sqlite3
import unittest
from unittest.mock import Mock, patch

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

    def test_live_publication_replay_and_failure(self):
        import json
        from contextlib import closing
        from types import SimpleNamespace
        with tempfile.TemporaryDirectory() as base, patch.object(sources, "Lookup", return_value=self.lookup):
            folder = Path(base)
            private = folder / "private.sqlite"
            public = folder / "sources.sqlite"
            args = SimpleNamespace(live_since=120, log=folder / "access.jsonl", output=public,
                                   snapshot=folder / "timing.sqlite", geo=folder, backfill=None, access_log=private)
            self.db.executescript("CREATE TABLE traffic(at,requests); INSERT INTO traffic VALUES(123,2)")
            self.db.execute("INSERT INTO metadata VALUES(0,150,?,0)", (b"secret",))
            self.db.commit()
            with closing(sqlite3.connect(args.snapshot)) as snapshot:
                self.db.backup(snapshot)
            sources.ingest(self.db, self.db, self.lookup, b"secret",
                           {**self.row, "_at": 50, "ingress_id": "c"*32}, legacy=True)
            self.db.execute("UPDATE metadata SET start=120,until=120")
            self.db.execute("INSERT INTO daily(day) VALUES(0),(86400)")
            self.db.commit()
            with closing(sqlite3.connect(public)) as dest:
                self.db.backup(dest)
            rows = [dict(self.row, timestamp="1970-01-01T00:02:03Z"),
                    dict(self.row, timestamp="1970-01-01T00:02:03Z", cdn="unknown", ingress_id="b"*32)]
            args.log.write_text("".join(json.dumps(row) + "\n" for row in rows))
            old = public.read_bytes()
            with patch.object(sources, "build_access", side_effect=ValueError("incomplete")):
                with self.assertRaises(ValueError):
                    sources.publish(args)
            self.assertEqual(old, public.read_bytes())
            self.assertFalse(private.exists())
            for isp in ("Example", "Updated"):
                self.lookup.locate.return_value = ("US", "", "", isp, 15169, "unknown", 4)
                sources.publish(args)
                with closing(sqlite3.connect(private)) as log, closing(sqlite3.connect(public)) as main:
                    self.assertEqual(log.execute("SELECT id,client_ip,isp FROM entries ORDER BY id").fetchall(),
                                     [(1, "8.8.8.8", isp), (2, "", isp)])
                    self.assertEqual(log.execute("SELECT generation FROM publication").fetchone(),
                                     main.execute("SELECT generation FROM publication").fetchone())
                    self.assertEqual(main.execute("SELECT count(*) FROM sources").fetchone(), (2,))
                    self.assertEqual(main.execute("SELECT day FROM daily").fetchall(), [(86400,)])
            with closing(sqlite3.connect(private)) as log:
                epoch = log.execute("SELECT epoch FROM log_identity").fetchone()
            self.lookup.locate.return_value = ("CN", "", "", "Moved", 1234, "unknown", 4)
            # Rotation removes the row from the second scan after the first saw it.
            with patch.object(sources, "records", side_effect=[rows, []]):
                sources.publish(args)
            with closing(sqlite3.connect(private)) as log:
                self.assertEqual(log.execute("SELECT epoch FROM log_identity").fetchone(), epoch)
                self.assertEqual(log.execute("SELECT DISTINCT isp,asn FROM entries").fetchall(), [("Moved", 1234)])
            old_pair = public.read_bytes(), private.read_bytes()
            replace = sources.os.replace

            def fail_second(src, dst):
                if dst == private:
                    raise OSError("rename failed")
                replace(src, dst)

            with patch.object(sources.os, "replace", side_effect=fail_second):
                with self.assertRaises(OSError):
                    sources.publish(args)
            self.assertEqual(old_pair, (public.read_bytes(), private.read_bytes()))
            args.log.write_text("")
            args.access_log = folder / "incomplete.sqlite"
            with self.assertRaisesRegex(ValueError, "Missing private"):
                sources.publish(args)
            self.assertFalse(args.access_log.exists())
            self.assertEqual(old_pair[0], public.read_bytes())
            args.access_log = public
            with self.assertRaisesRegex(ValueError, "distinct"):
                sources.publish(args)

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
