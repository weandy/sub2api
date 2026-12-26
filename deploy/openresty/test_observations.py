import hashlib
import hmac
import json
import sqlite3
import tempfile
import unittest
from contextlib import closing
from pathlib import Path

import observations
from diagnostics_db import SCHEMA, build, carry_history, verify_overlap


class ObservationTest(unittest.TestCase):
    def test_allowlist_and_compact_session(self):
        edge = dict(_at=100, network_version='v2', peer_path='direct', cdn='dooki',
                    protocol='HTTP/2.0', status=200, join_id='ok', visitor_http='HTTP/2',
                    visitor_tls='TLSv1.3', node_tag='aabbccdd', content_length='1-5MB')
        turn = dict(tag='a'*24, bytes=1000, delta=-100, repeated_bytes=900,
                    cache_bp=100, previous_cache_bp=9500, tools_changed=True, secret='private')
        app = dict(_at=100, join_id='ok', status=200, single_send_account_verified=True,
                   lifecycle=dict(session=turn, sends=1, quality=dict(terminal_state='done')))
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / 'prior.sqlite'
            with closing(sqlite3.connect(path)) as db:
                db.executescript(SCHEMA)
                carry_history(db, path.parent/'absent', 0, 200)
                build(db, [app], [edge], b'salt', 0)
                self.assertEqual(db.execute('SELECT path FROM network').fetchone(), ('proxy',))
                row = db.execute('SELECT * FROM observations').fetchone()
                self.assertEqual(row[2:6], ('dooki', 'aabbccdd', 'unknown', 'unknown'))
                self.assertEqual(row[9:16], (1000, -100, None, None, 900, 100, 9500))
                self.assertNotIn('private', str(row))
                db.execute('INSERT INTO metadata VALUES (0,4000,?,0)', (b'salt',))
                db.commit()
            with closing(sqlite3.connect(':memory:')) as db:
                db.executescript(SCHEMA)
                carry_history(db, path, 0, 4300)
                self.assertEqual(row, db.execute('SELECT * FROM observations').fetchone())
                verify_overlap(db, path, 0)
        self.assertIsNone(observations.session(dict(app, single_send_account_verified=False), b'salt'))
        self.assertEqual(observations.ingress(dict(edge, cdn='cloudflare'))[0], 'unknown')

    def test_dooki_log_join(self):
        with tempfile.TemporaryDirectory() as root, closing(sqlite3.connect(':memory:')) as db:
            db.executescript(SCHEMA)
            key, rows = Path(root)/'key', Path(root)/'rows'
            key.write_bytes(b'x'*32)
            rows.write_text(json.dumps(dict(request_id='req-12345', protocol='HTTP/2.0', tls='TLSv1.3')))
            token = hmac.digest(key.read_bytes(), b'dooki:req-12345', hashlib.sha1)[:16].hex()
            for n in range(2):
                db.execute("INSERT INTO observations(event_tag,cdn,edge_tag) VALUES (?,'dooki',?)", (n, token))
                observations.import_visitors(db, rows, key)
                self.assertEqual(db.execute('SELECT protocol,tls FROM visitor_export').fetchall(),
                                 [('HTTP/2', 'TLSv1.3')] if n == 0 else [])
