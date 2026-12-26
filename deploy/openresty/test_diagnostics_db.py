import gzip
import json
import os
import sqlite3
import tempfile
import unittest
from collections import Counter
from contextlib import closing
from datetime import datetime, timedelta, timezone
from pathlib import Path
from unittest.mock import patch

from diagnostics_db import SCHEMA, build, carry_history, import_listener, main, metrics, records, speed_band, tag, verify_overlap
from listener_tcp import HEALTH_TABLE, LINK_TABLE, TABLE, check_support, deltas, peer_ranges, publish, save_samples, sockets
from upload_links import correlate, link_tags, merge_detail, timeline


class SnapshotTest(unittest.TestCase):
    def test_probe_index_and_business_summary(self):
        from upload_summary import edge_records, legacy_probe_key, summarize
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / "responses.jsonl"
            start = datetime.now(timezone.utc) - timedelta(seconds=1)
            event = dict(timestamp=start.isoformat(), ingress_id="a"*32, join_id="one",
                         status=400, content_length="10-20MB")
            path.write_text(json.dumps(event) + "\n" + json.dumps(dict(event, ingress_id="b"*32,
                            join_id="two", automation=0)) + "\n")
            keys = [legacy_probe_key(dict(event, _at=int(start.timestamp()), ingress_id=c*32)) for c in "ab"]
            path.with_suffix(".probe-index").write_text("\n".join(keys))
            edge = list(edge_records(path, start, start+timedelta(seconds=5), Counter()))
            self.assertEqual([e["automation"] for e in edge], [1, 0])
            diag = dict(declared_size="10-20MB", durations_ms=dict(body_read=90000),
                        body_progress=dict(complete=False, tail_wait_ms=100))
            app = [dict(e, diagnostics=diag) for e in edge]
            report = summarize(app, edge)
            self.assertEqual(report["ingress"]["excluded_large_probes"], 1)
            self.assertEqual(report["failed_uploads"]["requests"], 1)
            no_progress = [dict(e, diagnostics={"declared_size": "10-20MB"}) for e in app]
            self.assertEqual(summarize(no_progress, edge)["large_uploads"]["large_without_progress"], 1)
            with closing(sqlite3.connect(":memory:")) as db:
                db.executescript(SCHEMA)
                build(db, app, edge, b"test", 0)
                self.assertEqual(db.execute("SELECT sum(requests) FROM traffic").fetchone(), (2,))
                self.assertEqual(db.execute("SELECT count(*) FROM large").fetchone(), (2,))
                self.assertEqual(db.execute("SELECT large FROM probes").fetchall(), [(1,)])

    def test_late_probe_size_only_allows_completion(self):
        with tempfile.TemporaryDirectory() as root, closing(sqlite3.connect(":memory:")) as db:
            previous = Path(root) / "old.sqlite"
            with closing(sqlite3.connect(previous)) as old:
                old.executescript(SCHEMA)
                old.execute("INSERT INTO probes VALUES(100,1,'unknown',0)")
                old.commit()
                db.executescript(SCHEMA)
                db.execute("INSERT INTO probes VALUES(100,1,'unknown',1)")
                verify_overlap(db, previous, 0)
                db.execute("UPDATE probes SET at=101")
                with self.assertRaisesRegex(ValueError, "incomplete probes"):
                    verify_overlap(db, previous, 0)
                old.execute("UPDATE probes SET large=1")
                old.commit()
                db.execute("UPDATE probes SET at=100,large=0")
                with self.assertRaisesRegex(ValueError, "incomplete probes"):
                    verify_overlap(db, previous, 0)

    def test_upstream_subintervals(self):
        from diagnostics_db import lifecycle, transfer
        attempt = dict(status=200, start_ms=100, elapsed_ms=400, first_byte_ms=380,
                       connect_ms=20, wait_header_ms=300)
        diag = dict(sends=1, attempts=[attempt], quality=dict(terminal_state="completed"),
                    offsets_ms=dict(first_frame=505, first_visible_output=525),
                    body_progress=dict(complete=True, body_received_bytes=11000000))
        event = dict(diagnostics=diag)
        size, phases = transfer(event, lifecycle(event))
        self.assertEqual(size, 11000000)
        self.assertEqual(json.loads(phases), dict(connect=20, wait_byte=280, header_read=20,
                                                 header_to_frame=5, frame_to_visible=20))
        attempt.update(wait_byte_ms=279, header_read_ms=20)
        self.assertEqual(json.loads(transfer(event, lifecycle(event))[1])["wait_byte"], 279)
        diag["sends"] = 2
        self.assertEqual(transfer(event, lifecycle(event)), (size, "{}"))
        compact = dict(lifecycle=dict(sends=1, header=400, wait_header=200, wait_byte=200, header_read=0,
                                      quality=diag["quality"], body_received_bytes=100))
        self.assertEqual(transfer(compact, lifecycle(compact)), (100, '{"wait_byte":200,"header_read":0}'))

    def test_rotation_and_discard_metrics(self):
        lines = [f"42 0 192.0.2.1:443 198.51.100.1:{i+1} sk:{i:x} skmem:(r80,rb100,t0) "
                 "rtt:1.2/0.6 bytes_received:1234" for i in range(700)]
        a, b = {}, {}
        sockets(lines, [], b"x"*32, a, 0)
        sockets(lines[::-1], [], b"x"*32, b, 1)
        self.assertEqual(len(a.keys() | b.keys()), 700)
        self.assertEqual(len(a), 512)
        with closing(sqlite3.connect(":memory:")) as db:
            db.execute(LINK_TABLE)
            db.execute(HEALTH_TABLE)
            save_samples(db, 1000, 1251, a.values(), observed=700)
            save_samples(db, 2000, 2100, b.values(), observed=700)
            self.assertEqual(db.execute("SELECT truncated,saved,discarded,oldest_ms FROM sample_health "
                                        "ORDER BY at_ms").fetchall(), [(188, 0, 1, None), (188, 512, 0, 2000)])

    def test_conflict_survives_expiry_and_refresh_cutoff(self):
        def observed(mode, check):
            return json.dumps(dict(coverage=mode, instance_check=check, stalls=[dict(tcp={})],
                                   tcp=dict(covered_ms=1000 if mode == "sampled" else 0, samples=2)))
        one, pair = observed("point_only", "a"), observed("sampled", "a")
        conflict = json.dumps(dict(coverage="ambiguous", stalls=[{}]))
        self.assertEqual(merge_detail(one, pair), pair)
        self.assertEqual(merge_detail(pair, conflict), conflict)
        self.assertEqual(merge_detail(conflict, pair), conflict)
        rejected = json.loads(merge_detail(pair, observed("sampled", "b")))
        self.assertEqual(rejected, json.loads(conflict))
        with tempfile.TemporaryDirectory() as root:
            previous = Path(root) / "old.sqlite"
            for until, detail in [(200, conflict), (4200, pair), (4800, None)]:
                new = Path(root) / "new.sqlite"
                with closing(sqlite3.connect(new)) as db:
                    db.executescript(SCHEMA)
                    _, cutoff, salt = carry_history(db, previous, 0, until)
                    if detail:
                        db.execute("INSERT INTO upload_links VALUES (100,1,NULL,NULL,?)", (detail,))
                    verify_overlap(db, previous, cutoff)
                    self.assertEqual(db.execute("SELECT detail FROM upload_links").fetchone()[0], conflict)
                    db.execute("INSERT INTO metadata VALUES (0,?,?,0)", (until, salt))
                    db.commit()
                new.replace(previous)

    def test_link_socket_identity_and_read_boundaries(self):
        line = ("42 0 192.0.2.1:443 [::ffff:198.51.100.1]:1200 sk:abc skmem:(r80,rb100,t0) "
                "rtt:1.2/0.6 bytes_received:1234 retrans:0/2 rcv_ooopack:1")
        samples = {}
        sockets([line], [], b"x"*32, samples)
        row = samples["abc"]
        self.assertEqual(row[2:], (1234, 42, 80, 100, 1200, 600, 2, 1))
        self.assertNotIn(b"198.51", row[0])
        with closing(sqlite3.connect(":memory:")) as db:
            db.execute(LINK_TABLE)
            for ms in (999, 2000, 3000, 4000, 6000, 7000):
                save_samples(db, ms, ms+5, [(*row[:2], ms, *row[3:])])
            def sample():
                d = dict(start=1000, length=6000, stalls=[dict(offset_ms=1500, duration_ms=3500)])
                correlate(db, row[0], d)
                return d
            d = sample()
            self.assertEqual(d["tcp"]["samples"], 4)
            self.assertEqual(d["tcp"]["covered_ms"], 2000)
            self.assertEqual(d["stalls"][0]["tcp"]["received"], 1000)
            db.execute("UPDATE socket_samples SET received=0 WHERE start_ms=4000")
            self.assertEqual(sample()["coverage"], "ambiguous")
            db.execute("UPDATE socket_samples SET received=start_ms,instance='other' WHERE start_ms=4000")
            self.assertEqual(sample()["coverage"], "ambiguous")
            save_samples(db, 11000000, 11000010, [])
            self.assertEqual(sample()["coverage"], "no_sample")

    def test_upload_link_upgrade_retention_and_redaction(self):
        link = ":".join([c*32 for c in "abc"])
        self.assertIsNone(link_tags(link, "unverified", b"salt")[2])
        self.assertIsNone(link_tags("sensitive", "direct", b"salt"))
        stalls = [dict(offset_ms=1000, duration_ms=1200, at_bytes=100, before_kBps=200, secret="sensitive"),
                  dict(offset_ms=6000, duration_ms=4900, at_bytes=500, after_kBps=120)]
        p = dict(read_start_unix_ms=1000, body_stall_1s_count=2, stalls=stalls)
        diag = dict(declared_size="10-20MB", durations_ms=dict(body_read=12000), body_progress=p)
        self.assertIsNone(timeline(dict(diag, body_progress=dict(p, stalls=stalls[::-1]))))
        app = [dict(_at=100, join_id="a", status=200, diagnostics=diag)]
        edge = dict(_at=100, join_id="a", status=200, network_version="v2", protocol="HTTP/2.0",
                    peer_path="direct", link=link)
        with tempfile.TemporaryDirectory() as root, closing(sqlite3.connect(":memory:")) as listener:
            listener.execute(LINK_TABLE)
            for ms in (2200, 3200):
                save_samples(listener, ms, ms+1, [(bytes.fromhex("a"*32), b"cookie", ms, 0, 1, 2, 3, 4, 0, 0)])
            previous = Path(root) / "old.sqlite"
            with closing(sqlite3.connect(previous)) as old:
                old.executescript(SCHEMA)
                build(old, app, [edge], b"salt", 0, listener)
                old.execute("INSERT INTO metadata VALUES (0,110,?,0)", (b"salt",))
                old.commit()
            with closing(sqlite3.connect(":memory:")) as db:
                db.executescript(SCHEMA)
                _, cutoff, salt = carry_history(db, previous, 0, 200)
                build(db, app, [edge], salt, cutoff)
                verify_overlap(db, previous, cutoff)
                raw = db.execute("SELECT detail FROM upload_links").fetchone()[0]
                d = json.loads(raw)
                self.assertTrue(d["shared_possible"])
                self.assertEqual(d["coverage"], "sampled")
                self.assertEqual(d["durations_near_5s"], 1)
                self.assertEqual(d["periods_near_5s"], 1)
                for value in ("cookie", "sensitive", "start", link):
                    self.assertNotIn(value, raw)
                db.execute("DELETE FROM upload_links")
                with self.assertRaisesRegex(ValueError, "incomplete upload link"):
                    verify_overlap(db, previous, cutoff)
            with closing(sqlite3.connect(":memory:")) as db:
                db.executescript(SCHEMA)
                build(db, app, [edge, edge], b"salt", 0)
                self.assertEqual(db.execute("SELECT count(*) FROM upload_links").fetchone()[0], 0)

    def test_network_upgrade_and_rollback_preserve_curves(self):
        template = Path(__file__).with_name("diagnostics-http.conf").read_text()
        self.assertIn('"ingress_generation":"v1","network_version":"v2"', template)
        diag = dict(declared_size="10-20MB", body_progress=dict(curve=dict(at_25_ms=1700)))
        app = [dict(_at=100, join_id="a", status=200, diagnostics=diag)]
        edge = dict(_at=100, join_id="a", status=200, ingress_generation="v1", protocol="HTTP/2.0")
        with tempfile.TemporaryDirectory() as root:
            previous = Path(root) / "old.sqlite"
            with closing(sqlite3.connect(previous)) as old:
                old.executescript(SCHEMA)
                build(old, app, [edge], b"salt", 0)
                old.execute("DROP TABLE network")
                old.execute("DROP TABLE listener_tcp")
                old.execute("INSERT INTO metadata VALUES (0,110,?,0)", (b"salt",))
                old.commit()
            with closing(sqlite3.connect(":memory:")) as db:
                db.executescript(SCHEMA)
                _, cutoff, salt = carry_history(db, previous, 0, 200)
                build(db, app, [dict(edge, network_version="v2", peer_path="direct")], salt, cutoff)
                verify_overlap(db, previous, cutoff)
                self.assertEqual(db.execute("SELECT path FROM network").fetchone(), ("direct",))
                self.assertEqual(json.loads(db.execute("SELECT data FROM large").fetchone()[0])["transport"]["generation"], "v1")

    def test_listener_partial_sample_and_missing_support(self):
        line = ("0 0 192.0.2.1:443 198.51.100.1:1200 ino:1 sk:abc cgroup:/test <-> ts sack "
                "cubic wscale:8,7 rto:200 rtt:1.2/0.6 mss:1400 segs_out:12 segs_in:5 data_segs_out:11 "
                "data_segs_in:3 retrans:0/2 rcv_ooopack:1")
        with patch("sys.stderr"), patch("builtins.print") as report:
            self.assertEqual(sockets([line, "bad", line.replace("rtt:", "rcv_rtt:")], []),
                             {"abc": ("other", (11, 2, 3, 1))})
            report.assert_called_once()
            with self.assertRaises(ValueError):
                sockets([line, line], [])
        with patch("socket.socket") as probe, patch("socket.TCP_INFO", 11, create=True), \
                patch.object(Path, "read_bytes", return_value=b"sk:"):
            probe.return_value.__enter__.return_value.getsockopt.return_value = bytes(248)
            with self.assertRaises(RuntimeError):
                check_support()
        with patch.object(Path, "is_file", side_effect=PermissionError), patch("builtins.print"):
            import_listener(None, Path("denied.sqlite"), 0, 180)

    def test_network_overlap_and_whitelist(self):
        edge = dict(ingress_generation="v1", network_version="v2", peer_path="direct", edge="HKG", protocol="HTTP/2.0",
                    peer_rtt="lt10", peer_rttvar="5-20", connection_use="reused", content_length="10-20MB",
                    status=200, _at=100, join_id="a")
        edges = [edge, dict(edge, _at=102, join_id="", ingress_id="1" * 32, status=499, peer_path="cloudflare",
                            peer_rttvar="sensitive", connection_use="sensitive"),
                 dict(edge, join_id="b", network_version=None), dict(edge, join_id="c", peer_path="sensitive"),
                 dict(edge, join_id="d", protocol="HTTP/3.0"), dict(edge, join_id="e"), dict(edge, join_id="e")]
        with tempfile.TemporaryDirectory() as root:
            previous = Path(root) / "old.sqlite"
            with closing(sqlite3.connect(previous)) as db:
                db.executescript(SCHEMA)
                build(db, [], edges, b"salt", 0)
                rows = db.execute("SELECT path,edge,status,rtt,rttvar,reuse FROM network ORDER BY rowid").fetchall()
                self.assertEqual(rows, [("direct", "", 200, "lt10", "5-20", "reused"),
                                        ("cloudflare", "HKG", 499, "lt10", "unknown", "unknown"),
                                        ("direct", "", 200, "unknown", "unknown", "unknown")])
                db.execute("INSERT INTO metadata VALUES (0,3701,?,0)", (b"salt",))
                db.commit()
            with closing(sqlite3.connect(":memory:")) as db:
                db.executescript(SCHEMA)
                _, cutoff, salt = carry_history(db, previous, 0, 4000)
                self.assertEqual(db.execute("SELECT count(*) FROM network").fetchone()[0], 2)
                build(db, [], edges, salt, cutoff)
                verify_overlap(db, previous, cutoff)
                db.execute("UPDATE network SET rttvar='lt5' WHERE at=102")
                with self.assertRaisesRegex(ValueError, "incomplete network"):
                    verify_overlap(db, previous, cutoff)

    def test_listener_deltas_and_closed_minutes(self):
        config = Path(__file__).with_name("diagnostics-http.conf").read_text()
        rules = peer_ranges(config.replace("default direct;", "default direct;\n192.0.2.1 proxy;"))
        line = "0 0 [::]:443 [::ffff:192.0.2.1]:101 sk:abc rtt:1/2 data_segs_in:8 retrans:0/3"
        a = sockets([line], rules)
        b = sockets([line.replace("0/3", "1/5") + " rcv_ooopack:4", line.replace("abc", "def")], rules)
        self.assertEqual(deltas(b, a)["proxy"]["socket_intervals"], 0)
        counts = deltas(a, b)
        self.assertEqual(counts["proxy"]["socket_intervals"], 1)
        self.assertEqual(counts["proxy"]["retrans_out"], 2)
        self.assertEqual(counts["proxy"]["ooo_in"], 4)
        self.assertEqual(sockets([line.replace("::ffff:192.0.2.1", "2606:4700::1")], rules)["abc"][0], "cloudflare")
        with tempfile.TemporaryDirectory() as root:
            source = Path(root) / "tcp.sqlite"
            with closing(sqlite3.connect(source)) as listener:
                listener.execute(TABLE)
                for at in [0, 60, 120]:
                    publish(listener, at, counts)
            with closing(sqlite3.connect(":memory:")) as db:
                db.executescript(SCHEMA)
                for _ in range(2):
                    import_listener(db, source, 1, 179)
                self.assertEqual(db.execute("SELECT count(*),sum(retrans_out),sum(ooo_in) FROM listener_tcp").fetchone(),
                                 (3, 2, 4))

    def test_small_nonzero_repeat(self):
        from diagnostics_db import wait_factors
        from observations import session
        turn = dict(tag="a"*24, bytes=11000000, delta=1, account_changed=False,
                    model_changed=False, route_changed=False, previous_wait_ms=0)
        event = dict(status=200, single_send_account_verified=True,
                     lifecycle=dict(workload={}, sends=1, session=turn))
        for count, expected in ((0, 0), (500, 1), (11000000, 10000), (11000001, None)):
            turn["repeated_bytes"] = count
            self.assertEqual(wait_factors(event, session(event, b"salt"))[-1], expected)

    def test_wait_details(self):
        from diagnostics_db import lifecycle, wait_details
        from observations import session
        quality = dict(terminal_state="completed", startup=dict(max_gap_ms=58000, after="reasoning",
                                                               heartbeats=0, text=True, reasoning=True, tool=False, private="secret"))
        source = dict(sends=1, quality=quality, header=100, first_created=100, first_progress=105,
                      first_reasoning=123, first_visible_output=58123, first_content_flush=58125,
                      first_text=58123, first_tool=58123, workload=dict(stream=True, input_tokens=200),
                      session=dict(tag="a"*24, comparison_tag="b"*24, bytes=100))
        for full in (True, False):
            event = dict(single_send_account_verified=True, status=200)
            if full:
                event["diagnostics"] = dict(source, offsets_ms=source,
                    attempts=[dict(status=200, start_ms=10, elapsed_ms=90)])
            else:
                event["lifecycle"] = source
            n, key, data = wait_details(event, session(event, b"salt"), b"salt", lifecycle(event))
            self.assertEqual((n, len(key)), (200, 32))
            self.assertEqual(json.loads(data), dict(created=0, progress=5, reasoning=23, visible=58023, text=58023,
                                                    flush=2, max_gap_ms=58000, after="reasoning", heartbeats=0))
        source["workload"]["input_tokens"] = True
        quality.pop("startup")
        self.assertIsNone(wait_details(event, None, b"salt", lifecycle(event)))

    def test_workload_scope_and_curve(self):
        quality = dict(terminal_state="completed", output_tokens_per_second=83.7)
        profile = dict(model="gpt-6.3-astra", requested_effort="private", effort="high", stream=True,
                       input_tokens=200, uncached_tokens=0, account_active=3, account_limit=10,
                       input="32-128k", output="lt1k", ratio="ge90", read="private", creation="0")
        curve = dict(at_512kb_ms=0, longest_slow_ms=33000, private=1234, tail_kbps=-1)
        session = dict(tag="a"*24, bytes=100, delta=-10, repeated_bytes=70, previous_wait_ms=0,
                       route_changed=False, model_changed=False, account_changed=False)
        diag = dict(quality=quality, workload=profile, session=session, sends=1, declared_size="10-20MB",
                    attempts=[dict(status=200, wait_header_ms=140, start_ms=60000, elapsed_ms=210)],
                    offsets_ms=dict(first_visible_output=60500), body_progress=dict(curve=curve, complete=True))
        compact = dict(profile, uncached_tokens=27, account_active=True)
        summary = dict(quality=quality, workload=compact, session=dict(session, route_changed=True),
                       sends=1, send=100, wait_header=0, first_visible_output=501)
        access = dict(component="http.access", method="POST", path="/responses", account_id=17)
        app, edges = [], []
        for i, case in enumerate(("full", "compact", "duplicate", "unverified", "retry", "disconnect",
                                  "edge_error", "app_error", "no_access", "invalid_state", "legacy")):
            event = dict(join_id=case, status=200, _at=100+i, single_send_account_verified=True, lifecycle=summary)
            if case == "full":
                del event["lifecycle"]
                event["diagnostics"] = diag
            if case == "retry":
                event["lifecycle"] = dict(summary, sends=2)
            if case == "unverified":
                event["single_send_account_verified"] = False
            if case == "legacy":
                event["lifecycle"] = dict(summary, workload=None)
            if case == "disconnect":
                event["lifecycle"] = dict(summary, quality=dict(quality, disconnect_stage="first_frame"))
            if case == "invalid_state":
                event["lifecycle"] = dict(summary, quality=dict(quality, terminal_state="incomplete"))
            if case == "app_error":
                event["status"] = 500
            if case != "no_access":
                app.append(dict(access, request_id=case))
            if case == "duplicate":
                app.append(dict(access, request_id=case))
            app.append(event)
            edges.append(dict(join_id=case, _at=100+i, status=499 if case == "edge_error" else 200,
                              protocol="HTTP/2.0", peer_rtt="100-200", ingress_generation="v1"))
        with tempfile.TemporaryDirectory() as root:
            previous = Path(root) / "old.sqlite"
            with closing(sqlite3.connect(previous)) as db:
                db.executescript(SCHEMA)
                build(db, app, edges, b"salt", 0)
                rows = db.execute("SELECT account_tag,wait_ms,visible_ms,is_large FROM workloads ORDER BY at").fetchall()
                self.assertEqual(db.execute("SELECT input_tokens FROM wait_details").fetchall(), [(200,), (200,)])
                owner = tag(b"salt", "account", 17)
                self.assertEqual(rows, [(owner, 140, 500, 1), (owner, 0, 401, 0)])
                self.assertNotIn("private", str(db.execute("SELECT * FROM workloads").fetchall()))
                self.assertEqual(db.execute("SELECT uncached,active,capacity,previous_ms,growth_bytes,repeated_bp "
                                            "FROM wait_factors ORDER BY at").fetchall(),
                                 [(0, 3, 10, 0, -10, 7000), (27, None, None, None, None, None)])
                data = json.loads(db.execute("SELECT data FROM large").fetchone()[0])
                self.assertEqual(data["curve"], {"at_512kb_ms": 0, "longest_slow_ms": 33000})
                self.assertEqual(data["transport"]["peer_rtt"], "100-200")
                db.execute("INSERT INTO metadata VALUES (0,3701,?,0)", (b"salt",))
                db.commit()
            with closing(sqlite3.connect(":memory:")) as db:
                db.executescript(SCHEMA)
                _, cutoff, salt = carry_history(db, previous, 0, 4000)
                self.assertEqual(cutoff, 101)
                build(db, app, edges, salt, cutoff)
                verify_overlap(db, previous, 0)
                db.execute("UPDATE wait_details SET input_tokens=201 WHERE at=101")
                with self.assertRaisesRegex(ValueError, "incomplete wait_details"):
                    verify_overlap(db, previous, cutoff)
                db.execute("UPDATE wait_details SET input_tokens=200 WHERE at=101")
                db.execute("UPDATE wait_factors SET uncached=42 WHERE at=101")
                with self.assertRaisesRegex(ValueError, "incomplete wait_factors"):
                    verify_overlap(db, previous, cutoff)
                db.execute("UPDATE wait_factors SET uncached=27 WHERE at=101")
                db.execute("DELETE FROM workloads WHERE at=101")
                with self.assertRaisesRegex(ValueError, "incomplete workload"):
                    verify_overlap(db, previous, cutoff)

    def test_upgrade_without_workloads(self):
        with tempfile.TemporaryDirectory() as root:
            previous = Path(root) / "old.sqlite"
            with closing(sqlite3.connect(previous)) as old:
                old.executescript(SCHEMA)
                old.execute("DROP TABLE workloads")
                old.execute("DROP TABLE wait_factors")
                old.execute("DROP TABLE wait_details")
                old.execute("DROP TABLE network")
                old.execute("DROP TABLE listener_tcp")
                old.execute("INSERT INTO metadata VALUES (0,5000,?,0)", (b"salt",))
                old.commit()
            with closing(sqlite3.connect(":memory:")) as db:
                db.executescript(SCHEMA)
                self.assertEqual(carry_history(db, previous, 0, 5200), (0, 1400, b"salt"))
                verify_overlap(db, previous, 1400)

    def test_upgrade_legacy_untagged_disconnect_requires_unique_proxy_and_same_bucket(self):
        edge = dict(join_id="", ingress_id="f" * 32, content_length=">20MB", _at=150, status=499, edge="LAX")
        with tempfile.TemporaryDirectory() as root:
            previous = Path(root) / "old.sqlite"
            with closing(sqlite3.connect(previous)) as old:
                old.executescript(SCHEMA)
                build(old, [], [dict(edge, ingress_id="")], b"salt", 0)
                old.commit()
            for candidate, valid in [(edge, True), (dict(edge, edge="HKG"), False),
                                     (dict(edge, status=400), False), (dict(edge, join_id="other"), False)]:
                with closing(sqlite3.connect(":memory:")) as db:
                    db.executescript(SCHEMA)
                    build(db, [], [candidate], b"salt", 0)
                    if valid:
                        verify_overlap(db, previous, 0)
                    else:
                        with self.assertRaisesRegex(ValueError, "incomplete diagnostic"):
                            verify_overlap(db, previous, 0)

    def test_summary_rejects_mismatch_and_duplicate_compact_record(self):
        from upload_summary import summarize
        key = "c" * 32
        diag = dict(declared_size=">20MB", body_progress=dict(complete=True, body_max_gap_ms=0), durations_ms=dict(body_read=900))
        event = dict(join_id="one", ingress_id=key, status=200, diagnostics=diag)
        edge = dict(join_id="one", ingress_id=key, edge="AMS", status=200)
        for app, entry in [([event], dict(edge, ingress_id="d" * 32)),
                           ([event, dict(join_id="two", ingress_id=key, upload_ms=0)], edge)]:
            self.assertNotIn("AMS", summarize(app, [entry])["edge"])

    def test_pre_header_failure_and_compact_lifecycle(self):
        proxy = "d" * 32
        quality = dict(terminal_state="eof", disconnect_stage="read_begin", private="redact")
        diag = dict(declared_size=">20MB", body_progress=dict(complete=False),
                    durations_ms=dict(body_read=5100, total=5200), quality=quality)
        app = [dict(join_id="application", ingress_id=proxy, diagnostics=diag, status=400, _at=120),
               dict(join_id="compact", status=200, upload_ms=0, _at=133,
                    lifecycle=dict(quality=dict(terminal_state="completed"), total=80, first_flush=0))]
        edges = [dict(join_id="", ingress_id=proxy, status=499, content_length=">20MB", _at=121),
                 dict(join_id="compact", status=200, content_length="0-1MB", _at=133)]
        with tempfile.TemporaryDirectory() as root:
            previous = Path(root) / "old.sqlite"
            with closing(sqlite3.connect(previous)) as db:
                db.executescript(SCHEMA)
                build(db, app, edges, b"salt", 0)
                self.assertEqual(db.execute("SELECT status,count(data) FROM large").fetchall(), [(499, 1)])
                rows = db.execute("SELECT status,app_status,data FROM lifecycle ORDER BY at").fetchall()
                self.assertEqual(rows[0][:2], (499, 400))
                self.assertEqual(json.loads(rows[0][2])["disconnect_stage"], "read_begin")
                self.assertNotIn("redact", rows[0][2])
                self.assertEqual(json.loads(rows[1][2])["first_flush"], 0)
                db.execute("INSERT INTO metadata VALUES (0,3730,?,0)", (b"salt",))
                db.commit()
            with closing(sqlite3.connect(":memory:")) as db:
                db.executescript(SCHEMA)
                _, cutoff, salt = carry_history(db, previous, 0, 3830)
                build(db, app, edges, salt, cutoff)
                verify_overlap(db, previous, 0)
                db.execute("DELETE FROM lifecycle WHERE at=133")
                with self.assertRaisesRegex(ValueError, "incomplete lifecycle"):
                    verify_overlap(db, previous, cutoff)

    def test_no_guess_on_conflicting_or_duplicate_proxy_keys(self):
        proxy = "e" * 32
        diag = dict(declared_size=">20MB", quality=dict(terminal_state="eof"))
        app = dict(join_id="application", ingress_id=proxy, diagnostics=diag, status=400, _at=100)
        edge = dict(join_id="", ingress_id=proxy, content_length=">20MB", status=499, _at=101)
        for events, edges in [([app, dict(app, join_id="other")], [edge]),
                              ([app], [edge, edge]), ([app], [dict(edge, join_id="other")]),
                              ([app], [dict(edge, ingress_id="bad")])]:
            with closing(sqlite3.connect(":memory:")) as db:
                db.executescript(SCHEMA)
                build(db, events, edges, b"salt", 0)
                self.assertEqual(db.execute("SELECT count(data) FROM large").fetchone()[0], 0)
                self.assertEqual(db.execute("SELECT count(*) FROM lifecycle").fetchone()[0], 0)

    def test_all_sizes_cover_compact_legacy_unmeasured_and_ambiguous_reads(self):
        keys = ["full", "compact", "zero", "legacy", "bad", "repeat", "repeat", "failed", "dup", "ambiguous"]
        edges = [dict(join_id=k, _at=120, status=499 if k == "failed" else 200,
                      content_length="0-1MB", edge="HKG") for k in keys]
        audit = dict(stage="http", method="POST", path="/responses", user_id=9)
        app = [dict(audit, request_id=k) for k in set(keys)]
        app.append(dict(audit, request_id="ambiguous", user_id=10))
        diag = dict(body_progress=dict(complete=True, body_received_bytes=201234), durations_ms=dict(body_read=500))
        app.extend([dict(join_id="full", status=200, diagnostics=diag),
                    dict(join_id="bad", status=503, diagnostics=diag),
                    dict(join_id="zero", status=200, upload_ms=0)])
        app.extend(dict(join_id=k, status=200, upload_ms=400, upload_kBps=501)
                   for k in ("compact", "repeat", "dup", "dup", "ambiguous", "failed"))
        with tempfile.TemporaryDirectory() as root, closing(sqlite3.connect(":memory:")) as db:
            output = Path(root) / "old.sqlite"
            with closing(sqlite3.connect(output)) as old:
                old.executescript(SCHEMA)
                build(old, app, edges, b"salt", 0)
                rows = old.execute("SELECT read_ms,kbps FROM uploads ORDER BY read_ms").fetchall()
                self.assertEqual(rows, [(None, None), (None, None), (0, None), (400, 501), (500, 402)])
                self.assertEqual(old.execute("SELECT count(*) FROM large").fetchone()[0], 0)
                old.execute("INSERT INTO metadata VALUES (0,3800,?,0)", (b"salt",))
                old.commit()
            db.executescript(SCHEMA)
            self.assertEqual(carry_history(db, output, 0, 4000), (0, 200, b"salt"))
            verify_overlap(db, output, 0)
            db.execute("UPDATE uploads SET kbps=NULL WHERE read_ms=400")
            with self.assertRaisesRegex(ValueError, "incomplete upload"):
                verify_overlap(db, output, 0)
            with closing(sqlite3.connect(output)) as old:
                old.execute("DROP TABLE uploads")
            with closing(sqlite3.connect(":memory:")) as upgrade:
                upgrade.executescript(SCHEMA)
                self.assertEqual(carry_history(upgrade, output, 0, 4000), (0, 200, b"salt"))
                self.assertEqual(upgrade.execute("SELECT since FROM upload_window").fetchone(), (200,))
                self.assertEqual(upgrade.execute("SELECT sum(requests) FROM traffic").fetchone(), (len(edges),))
                verify_overlap(upgrade, output, 200)

    def test_long_stream_reuses_only_verified_ingress_identity(self):
        audit = dict(stage="http", method="POST", path="/responses", user_id=9, request_id="long", _at=3500)
        timing = dict(join_id="long", status=200, upload_ms=400, upload_kBps=501, _at=7250)
        edge = dict(join_id="long", status=200, content_length="0-1MB", edge="HKG", _at=7250)
        with tempfile.TemporaryDirectory() as root:
            previous = Path(root) / "old.sqlite"
            with closing(sqlite3.connect(previous)) as old:
                old.executescript(SCHEMA)
                old.execute("INSERT INTO metadata VALUES (0,10800,?,0)", (b"salt",))
                old.execute("INSERT INTO upload_window VALUES (0,NULL)")
                build(old, [audit, timing], [edge], b"salt", 6900)
                old.commit()
            for events, ingress, valid in [([timing], edge, True),
                                           ([timing, dict(audit, user_id=8)], edge, False),
                                           ([timing, audit, audit], edge, False),
                                           ([], edge, False),
                                           ([timing], dict(edge, edge="LAX"), False)]:
                with closing(sqlite3.connect(":memory:")) as db:
                    db.executescript(SCHEMA)
                    _, cutoff, salt = carry_history(db, previous, 0, 11100)
                    self.assertEqual(cutoff, 7200)
                    build(db, events, [ingress], salt, cutoff)
                    if valid:
                        verify_overlap(db, previous, cutoff)
                        self.assertEqual(db.execute("SELECT compact_since FROM upload_window").fetchone(), (7250,))
                    else:
                        with self.assertRaisesRegex(ValueError, "incomplete upload"):
                            verify_overlap(db, previous, cutoff)

    def test_large_stream_identity_survives_upgrade_and_non_200(self):
        audit = dict(stage="http", method="POST", path="/responses", user_id=9, request_id="long", _at=3500)
        timing = dict(join_id="long", status=200, _at=7250, diagnostics={
            "wire_size": "10-20MB", "body_progress": {"complete": True, "body_received_bytes": 11000000},
            "durations_ms": {"body_read": 5000}})
        for status, legacy in [(200, True), (499, False), (200, False)]:
            edge = dict(join_id="long", status=status, content_length="10-20MB", edge="HKG", _at=7250)
            with tempfile.TemporaryDirectory() as root:
                previous = Path(root) / "old.sqlite"
                with closing(sqlite3.connect(previous)) as old:
                    old.executescript(SCHEMA)
                    old.execute("INSERT INTO metadata VALUES (0,10800,?,0)", (b"salt",))
                    build(old, [audit, timing], [edge], b"salt", 6900)
                    old.execute("DROP TABLE upload_window")
                    if legacy:
                        old.execute("DROP TABLE uploads")
                    old.commit()
                with closing(sqlite3.connect(":memory:")) as db:
                    db.executescript(SCHEMA)
                    _, cutoff, salt = carry_history(db, previous, 0, 11100)
                    build(db, [timing], [edge], salt, cutoff)
                    verify_overlap(db, previous, cutoff)
                    self.assertEqual(db.execute("SELECT user_tag FROM large").fetchone(), (tag(salt, "user", 9),))
                    self.assertEqual(db.execute("SELECT count(*) FROM uploads").fetchone(), (int(status == 200),))

    def test_rebuild_keeps_audit_before_seven_day_boundary(self):
        now = datetime.now(timezone.utc).replace(microsecond=0)
        boundary = now - timedelta(days=7, seconds=15)
        before = (boundary - timedelta(minutes=2)).isoformat()
        after = (boundary + timedelta(minutes=2)).isoformat()
        audit = dict(time=before, stage="http", method="POST", path="/responses", user_id=9,
                     request_id="cross", msg="security_audit.gateway_check_start")
        diag = dict(time=after, msg="gateway.responses_diagnostics", join_id="cross",
                    diagnostics={"wire_size": "10-20MB", "durations_ms": {"body_read": 30000},
                                 "body_progress": {"complete": True, "body_received_bytes": 12000000}})
        ingress = [dict(timestamp=before, join_id="expired", status=200, content_length=">20MB"),
                   dict(timestamp=after, join_id="cross", status=200, content_length="10-20MB")]
        with tempfile.TemporaryDirectory() as root:
            output = Path(root) / "history.sqlite"
            edge = Path(root) / "edge.jsonl"
            edge.write_text("\n".join(map(json.dumps, ingress)))
            (Path(root) / "sub2api.log").write_text("\n".join(map(json.dumps, [audit, diag])))
            with closing(sqlite3.connect(output)) as old:
                old.executescript(SCHEMA)
                old.execute("ALTER TABLE large DROP COLUMN speed_band")
                old.execute("INSERT INTO metadata VALUES (?,?,?,0)",
                            (int(boundary.timestamp()) - 3600, int(now.timestamp()) - 300, b"salt"))
                old.commit()
            args = ["collector", "--app-dir", root, "--edge-log", str(edge), "--output", str(output),
                    "--since", (now - timedelta(days=8)).isoformat(), "--rebuild"]
            with patch("sys.argv", args):
                main()
            with closing(sqlite3.connect(output)) as db:
                self.assertEqual(db.execute("SELECT sum(requests) FROM traffic").fetchone(), (1,))
                self.assertEqual(db.execute("SELECT user_tag,speed_band FROM large").fetchall(),
                                 [(tag(b"salt", "user", 9), 0)])

    def test_speed_bands_and_missing_measurements(self):
        def sample(n, ms=20000, complete=True):
            return {"body_progress": {"complete": complete, "body_received_bytes": n},
                    "durations_ms": {"body_read": ms}, "wire_size": ">20MB"}

        for i, boundary in enumerate((10000000, 20000000, 40000000, 100000000)):
            self.assertEqual(speed_band(sample(boundary - 1)), i)
            self.assertEqual(speed_band(sample(boundary)), i + 1)
        for bad in ({}, sample(0), sample(True), sample(None), sample(100, 0),
                    sample(100, -1), sample(100, complete=False)):
            self.assertIsNone(speed_band(bad))
        app = [dict(join_id=k, _at=120, diagnostics=sample(21654321)) for k in ("ok", "failed")]
        edge = [dict(join_id="ok", _at=120, status=200), dict(join_id="failed", _at=120, status=499)]
        with closing(sqlite3.connect(":memory:")) as db:
            db.executescript(SCHEMA)
            build(db, app, edge, b"salt", 0)
            self.assertEqual(db.execute("SELECT speed_band FROM large ORDER BY status").fetchall(), [(2,), (None,)])
            self.assertNotIn("21654321", db.execute("SELECT data FROM large LIMIT 1").fetchone()[0])

    def test_join_and_redaction(self):
        diag = {"decoded_size": ">20MB", "body_progress": {"complete": True},
                "durations_ms": {"body_read": 32000, "auth": 3},
                "sends": 1, "attempts": [{"write_ms": 42, "wait_header_ms": 140}],
                "shape_status": "ok", "shape": {"text": {"bytes": "1-5MB"},
                "private": {"bytes": "1-5MB"}}, "body": "private"}
        audit = dict(method="POST", path="/v1/responses", request_id="unique")
        app = [dict(audit, stage="http", user_id=17), dict(audit, component="http.access", account_id=31)]
        app.extend(dict(join_id=k, diagnostics=diag, _at=120, single_send_account_verified=True) for k in
                   ("unique", "ambiguous", "duplicated", "duplicated", "missing"))
        edge = [dict(join_id="unique", content_length="unknown", status=499, _at=120, edge="LAX")]
        edge.extend(dict(join_id=k, content_length="10-20MB", status=499, _at=120)
                    for k in ("", "ambiguous", "ambiguous", "duplicated"))
        with closing(sqlite3.connect(":memory:")) as db:
            db.executescript(SCHEMA)
            self.assertEqual(build(db, app, edge, b"salt", 100), 5)
            self.assertEqual(db.execute("SELECT count(status),count(*) FROM large").fetchone(), (5, 9))
            user, account, raw = db.execute("SELECT user_tag,account_tag,data FROM large WHERE edge='LAX'").fetchone()
            self.assertEqual(user, tag(b"salt", "user", 17))
            self.assertEqual(account, tag(b"salt", "account", 31))
            self.assertNotIn("private", raw)
            self.assertEqual(json.loads(raw)["write"], 42)
            self.assertNotIn("write", json.loads(metrics(dict(diag, sends=2))))

    def test_legacy_failover_duplicate_and_missing_ids(self):
        diag = {"sends": 1, "attempts": [{"write_ms": 5}], "decoded_size": ">20MB"}
        app = [dict(join_id=k, diagnostics=diag, _at=120) for k in ("legacy", "failover", "mixed", "")]
        app[1]["single_send_account_verified"] = False
        app.append(dict(join_id="mixed", diagnostics={"decoded_size": "1-5MB"}, _at=120))
        app.extend(dict(component="http.access", method="POST", path="/responses",
                        request_id=k, account_id=23) for k in ("legacy", "failover"))
        edges = [dict(join_id=k, content_length=">20MB", status=499, _at=120)
                 for k in ("legacy", "failover", "mixed")]
        with closing(sqlite3.connect(":memory:")) as db:
            db.executescript(SCHEMA)
            build(db, app, edges, b"salt", 100)
            self.assertEqual(db.execute("SELECT count(data),count(account_tag) FROM large WHERE status=499").fetchone(), (2, 0))
            self.assertEqual(db.execute("SELECT count(*) FROM large WHERE status IS NULL").fetchone(), (2,))

    def test_late_ingress_reconciles_across_cutoff(self):
        app = [dict(join_id="late", diagnostics={"wire_size": ">20MB"}, _at=3599)]
        with closing(sqlite3.connect(":memory:")) as db:
            db.executescript(SCHEMA)
            build(db, app, [], b"salt", 0)
            build(db, app, [dict(join_id="late", status=499, _at=3601)], b"salt", 3600)
            self.assertEqual(db.execute("SELECT status FROM large").fetchall(), [(499,)])

    def test_same_second_replacement_and_legacy_snapshot(self):
        with tempfile.TemporaryDirectory() as root, closing(sqlite3.connect(":memory:")) as db:
            output = Path(root) / "history.sqlite"
            with closing(sqlite3.connect(output)) as old:
                old.executescript(SCHEMA)
                old.executescript("""
                    INSERT INTO metadata VALUES (0,7200,'salt',0);
                    INSERT INTO large VALUES (4001,'LAX',200,NULL,NULL,'{"body_read":12}',X'01',1);
                """)
            db.executescript(SCHEMA)
            db.execute("""INSERT INTO large VALUES (4001,'LAX',200,NULL,NULL,'{"body_read":37}',X'02',1)""")
            with self.assertRaisesRegex(ValueError, "incomplete diagnostic"):
                verify_overlap(db, output, 3600)
            db.execute("UPDATE large SET event_tag=X'01',user_tag=X'11'")
            with self.assertRaisesRegex(ValueError, "incomplete diagnostic"):
                verify_overlap(db, output, 3600)
            db.execute("UPDATE large SET event_tag=X'02'")
            db.execute("""UPDATE large SET data='{"body_read":12}'""")
            with self.assertRaisesRegex(ValueError, "incomplete diagnostic"):
                verify_overlap(db, output, 3600)
            db.execute("UPDATE large SET event_tag=X'01'")
            verify_overlap(db, output, 3600)
            db.execute("UPDATE large SET speed_band=NULL")
            with self.assertRaisesRegex(ValueError, "incomplete diagnostic"):
                verify_overlap(db, output, 3600)
            with closing(sqlite3.connect(output)) as old:
                old.execute("ALTER TABLE large DROP COLUMN speed_band")
            verify_overlap(db, output, 3600)
            self.assertEqual(carry_history(db, output, 100, 7800, rebuild=True), (100, 100, "salt"))
            with closing(sqlite3.connect(output)) as old:
                old.execute("ALTER TABLE large DROP COLUMN event_tag")
            self.assertEqual(carry_history(db, output, 100, 7800), (100, 100, "salt"))
            verify_overlap(db, output, 100)

    def test_rotation_and_incremental_window(self):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / "sub2api.log.gz"
            stamp = "2026-12-24T09:45:00Z"
            with gzip.open(path, "wt") as stream:
                event = {"component": "http.access"}
                stream.write(stamp + " INFO " + json.dumps(event) + "\n")
                stream.write(json.dumps(dict(event, time=stamp)) + "\n")
            start = datetime(2026, 12, 24, 9, tzinfo=timezone.utc)
            os.utime(path, (start.timestamp(), start.timestamp()))
            errors = Counter()
            rows = list(records([path], start, start.replace(hour=10), True, errors, include_access=True))
            self.assertFalse(errors)
            self.assertEqual(len(rows), 2)
            self.assertEqual(rows[0]["_at"], rows[1]["_at"])
            output = Path(root) / "history.sqlite"
            with closing(sqlite3.connect(output)) as db:
                db.executescript(SCHEMA)
                db.executescript("""
                    INSERT INTO metadata VALUES (0,7200,'salt',0);
                    INSERT INTO traffic VALUES (1,'unknown',1),(200,'>20MB',1),(3600,'>20MB',2);
                    ALTER TABLE large DROP COLUMN speed_band;
                    INSERT INTO large VALUES (200,'LAX',499,NULL,NULL,NULL,NULL);
                """)
            with closing(sqlite3.connect(":memory:")) as db:
                db.executescript(SCHEMA)
                self.assertEqual(carry_history(db, output, 100, 7800), (100, 3600, "salt"))
                self.assertEqual(db.execute("SELECT at FROM traffic").fetchall(), [(200,)])
                self.assertEqual(db.execute("SELECT at FROM large").fetchall(), [(200,)])
                self.assertIsNone(db.execute("SELECT speed_band FROM large").fetchone()[0])
                with self.assertRaisesRegex(ValueError, "incomplete ingress"):
                    verify_overlap(db, output, 3600)
                db.execute("INSERT INTO traffic VALUES (3600,'>20MB',2)")
                verify_overlap(db, output, 3600)
                db.execute("DELETE FROM large")
                with self.assertRaisesRegex(ValueError, "incomplete diagnostic"):
                    verify_overlap(db, output, 100)
