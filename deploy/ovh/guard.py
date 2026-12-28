"""Coordinate the OVH file lock with SystemOperationLockService."""

from contextlib import contextmanager
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess as sp
import sys
import uuid

ROOT = Path(__file__).resolve().parent.parent
LOCK = ROOT / "ovh-release.lock"
KEY = hashlib.sha256(b"global-system-operation-lock").hexdigest()
SCOPE = "admin.system.operations.global_lock"


def application_database():
    # The Postgres image's bootstrap database can differ from the live
    # application's database. Compose is also available during cold recovery.
    compose = Path("/root/sub2api-deploy/docker-compose.yml")
    rendered = sp.check_output(
        ["docker", "compose", "--project-directory", compose.parent,
         "-f", compose, "config", "--format", "json"],
        text=True, timeout=15,
    )
    database = json.loads(rendered)["services"]["sub2api"]["environment"]["DATABASE_DBNAME"]
    if not isinstance(database, str) or not re.fullmatch(r"[a-zA-Z0-9_][a-zA-Z0-9_-]*", database):
        raise RuntimeError("Invalid application database name")
    return database


def query(sql):
    return sp.check_output(
        [
            "docker",
            "exec",
            "-i",
            "sub2api-postgres",
            "sh",
            "-ec",
            'exec psql -XqAt -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1"',
            "ovh-guard",
            application_database(),
        ],
        input="SET statement_timeout='5s';\n" + sql,
        text=True,
        timeout=15,
    ).strip()


@contextmanager
def operation():
    # Only called under the host flock. Replace our own crashed lease, never
    # an in-flight admin operation. Allow delayed restart callbacks to fire.
    owner = "ovh-release-" + uuid.uuid4().hex
    result = query(f"""
        BEGIN;
        DELETE FROM idempotency_records
        WHERE scope='{SCOPE}' AND idempotency_key_hash='{KEY}'
          AND ((status <> 'processing' AND updated_at < now()-interval '2 seconds')
             OR locked_until < now()-interval '2 seconds'
             OR request_fingerprint ~ '^ovh-release-[0-9a-f]{{32}}$');
        INSERT INTO idempotency_records
          (scope,idempotency_key_hash,request_fingerprint,status,locked_until,expires_at)
        VALUES ('{SCOPE}','{KEY}','{owner}','processing',
                now()+interval '90 minutes',now()+interval '2 hours')
        ON CONFLICT DO NOTHING RETURNING id;
        COMMIT;
    """)
    if not result.isdecimal():
        raise RuntimeError("Admin update, rollback or restart in progress")
    try:
        yield owner
    finally:
        if not (ROOT / "ovh-transaction.json").exists():
            query(f"""DELETE FROM idempotency_records WHERE id={int(result)}
                      AND request_fingerprint='{owner}' AND scope='{SCOPE}';""")


def verify_owner(owner):
    if (
        not re.fullmatch("ovh-release-[0-9a-f]{32}", owner)
        or query(f"""
        SELECT 1 FROM idempotency_records WHERE scope='{SCOPE}'
        AND idempotency_key_hash='{KEY}' AND request_fingerprint='{owner}'
        AND status='processing' AND locked_until > now()+interval '20 minutes';
    """)
        != "1"
    ):
        raise RuntimeError("Missing system operation lease")


def check_parent():
    # Compatibility with the first adoption's publisher, which holds a
    # non-inheritable flock. A direct shell invocation must fail closed.
    stat = LOCK.stat()
    for line in Path("/proc/locks").read_text().splitlines():
        fields = line.split()
        if fields[1:5] != ["FLOCK", "ADVISORY", "WRITE", str(os.getppid())]:
            continue
        major, minor, inode = fields[5].split(":")
        if (
            int(inode) == stat.st_ino
            and os.makedev(int(major, 16), int(minor, 16)) == stat.st_dev
        ):
            return
    raise RuntimeError("Use the locked release entry point")


if __name__ == "__main__":
    if sys.argv[1] == "legacy":
        check_parent()
        if (ROOT / "ovh-transaction.json").exists():
            raise RuntimeError("Run release recover first")
        with operation() as owner:
            sp.run(
                ["bash", ROOT / "swap.sh", *sys.argv[2:]],
                check=True,
                env=dict(os.environ, OVH_OPERATION=owner, OVH_LEGACY="1"),
            )
    else:
        if not os.environ.get("OVH_LEGACY"):
            fd = int(os.environ["OVH_LOCK_FD"])
            if not os.path.samestat(os.fstat(fd), LOCK.stat()):
                raise RuntimeError("Wrong release lock")
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        verify_owner(os.environ["OVH_OPERATION"])
