"""Sample the host HTTPS listener and optionally retain short-lived link samples."""
import hmac
import ipaddress
import os
import re
import shutil
import socket
import sqlite3
import subprocess
import sys
import time
from collections import Counter
from pathlib import Path

TABLE = """CREATE TABLE IF NOT EXISTS listener_tcp (
    at INTEGER, peer TEXT, intervals INTEGER, socket_intervals INTEGER,
    data_out INTEGER, retrans_out INTEGER, data_in INTEGER, ooo_in INTEGER,
    PRIMARY KEY(at,peer))"""
PEERS = ("cloudflare", "proxy", "other")
INTERVAL = 5
LINK_TABLE = """CREATE TABLE IF NOT EXISTS socket_samples (
    start_ms INTEGER, end_ms INTEGER, peer BLOB, instance BLOB, received INTEGER,
    queue INTEGER, allocated INTEGER, capacity INTEGER, rtt_us INTEGER, variation_us INTEGER,
    retrans INTEGER, ooo INTEGER, PRIMARY KEY(start_ms,instance))"""


def packed(endpoint):
    addr, port = endpoint.rsplit(":", 1)
    ip = ipaddress.ip_address(addr.strip("[]"))
    if ip.version == 4:
        ip = ipaddress.IPv6Address("::ffff:" + str(ip))
    return ip.packed, port


def socket_sample(line, cookie, counts, key):
    queue, _, local, remote, info = line.split(None, 4)
    client, port = packed(remote)
    server, _ = packed(local)
    peer = hmac.digest(key, b"peer:" + client + server + port.encode() + b":443", "sha1")[:16]
    instance = hmac.digest(key, b"socket:" + cookie.encode(), "sha1")[:16]
    memory = re.search(r"skmem:\(r(\d+),rb(\d+)", info)
    received = re.search(r"\bbytes_received:(\d+)", info)
    rtt = re.search(r"\brtt:([\d.]+)/([\d.]+)", info)
    if memory and received and rtt:
        return (peer, instance, int(received[1]), int(queue), int(memory[1]), int(memory[2]),
                round(float(rtt[1])*1000), round(float(rtt[2])*1000), counts[1], counts[3])


def save_samples(db, start, end, rows, *, prune=True):
    with db:
        if prune:
            db.execute("DELETE FROM socket_samples WHERE start_ms<?", (start - 3*3600_000,))
            # Prune once a minute. At most 512 new points per tick.
            db.execute("""DELETE FROM socket_samples WHERE start_ms <=
                (SELECT start_ms FROM socket_samples ORDER BY start_ms DESC LIMIT 1 OFFSET 300000)""")
        if 0 <= end - start <= 250:
            db.executemany("INSERT OR IGNORE INTO socket_samples VALUES (?,?,?,?,?,?,?,?,?,?,?,?)",
                           ((start, end, *row) for row in rows))


def peer_ranges(config):
    block = config.split("geo $realip_remote_addr $sub2api_diag_peer {", 1)[1].split("}", 1)[0]
    ranges = []
    for rule in re.sub(r"#.*", "", block).split(";"):
        if not rule.strip() or rule.strip() == "default direct":
            continue
        prefix, name = rule.split()
        if name not in ("cloudflare", "proxy"):
            raise ValueError("unknown peer class")
        ranges.append((ipaddress.ip_network(prefix), name))
    if not any(name == "cloudflare" for _, name in ranges):
        raise ValueError("missing peer ranges")
    return sorted(ranges, key=lambda pair: -pair[0].prefixlen)


def check_support():
    # Linux UAPI tcp_info through tcpi_rcv_ooopack. No connection is made.
    with socket.socket() as probe:
        length = len(probe.getsockopt(socket.IPPROTO_TCP, socket.TCP_INFO, 512))
    binary = Path(shutil.which("ss") or "/usr/bin/ss").read_bytes()
    labels = (b"rcv_ooopack:", b"retrans:", b"data_segs_in:", b"data_segs_out:", b"sk:")
    if length < 228 or not all(label in binary for label in labels):
        raise RuntimeError("required Linux TCP_INFO or ss counters unavailable")


def parse_socket(line, ranges):
    # ss -H -O with a state filter omits the State column.
    fields = line.split(None, 4)
    if len(fields) < 5 or not fields[2].endswith(":443"):
        raise ValueError("unexpected socket layout")
    remote = ipaddress.ip_address(fields[3].rsplit(":", 1)[0].strip("[]"))
    remote = getattr(remote, "ipv4_mapped", None) or remote
    peer = next((name for net, name in ranges if remote in net), "other")
    cookie = re.search(r"\bsk:([0-9a-f]+)\b", fields[4])
    if not cookie or not re.search(r"\brtt:\d", fields[4]):
        raise ValueError("missing socket identity or TCP_INFO")
    # Supported iproute2 omits zero counters. retrans is outstanding/total.
    info = dict(re.findall(r"\b(data_segs_out|retrans|data_segs_in|rcv_ooopack):(\S+)", fields[4]))
    counts = (int(info.get("data_segs_out", 0)), int(info.get("retrans", "0/0").split("/")[1]),
              int(info.get("data_segs_in", 0)), int(info.get("rcv_ooopack", 0)))
    return cookie[1], (peer, counts)


def sockets(lines, ranges, key=None, samples=None):
    result, seen = {}, set()
    for line in lines:
        try:
            cookie, values = parse_socket(line, ranges)
        except (ValueError, IndexError):
            continue
        if cookie in seen:
            result.pop(cookie, None)
            continue
        seen.add(cookie)
        result[cookie] = values
        if key and samples is not None and len(samples) < 512:
            try:
                row = socket_sample(line, cookie, values[1], key)
                if row:
                    samples[cookie] = row
            except (ValueError, OverflowError):
                continue
    if samples is not None:
        for cookie in samples.keys() - result.keys():
            del samples[cookie]
    if len(result) < len(lines):
        print("TCP skipped sockets:", len(lines) - len(result), "of", len(lines), file=sys.stderr)
        if not result:
            raise ValueError("no usable TCP_INFO")
    return result


def deltas(previous, current):
    totals = {peer: Counter(intervals=1) for peer in PEERS}
    for cookie, (peer, values) in current.items():
        prior = previous.get(cookie)
        if not prior or prior[0] != peer:
            continue
        change = [v - p for v, p in zip(values, prior[1])]
        if min(change) < 0:
            continue
        totals[peer].update(socket_intervals=1, data_out=change[0], retrans_out=change[1],
                            data_in=change[2], ooo_in=change[3])
    return totals


def publish(db, minute, totals):
    with db:
        db.execute("DELETE FROM listener_tcp WHERE at<?", (minute - 7 * 86400,))
        for peer, row in totals.items():
            db.execute("INSERT OR IGNORE INTO listener_tcp VALUES (?,?,?,?,?,?,?,?)",
                       (minute, peer, row["intervals"], row["socket_intervals"], row["data_out"],
                        row["retrans_out"], row["data_in"], row["ooo_in"]))


def sample(ranges, key=None, samples=None):
    output = subprocess.check_output(["ss", "-HntiemO" if key else "-HntieO", "state", "established", "sport = :443"],
                                     text=True, timeout=3, stderr=subprocess.DEVNULL)
    return sockets(output.splitlines(), ranges, key, samples)


def main():
    check_support()
    ranges = peer_ranges(Path(__file__).with_name("diagnostics-http.conf").read_text())
    db = sqlite3.connect(sys.argv[1])
    db.execute(TABLE)
    credentials = os.environ.get("CREDENTIALS_DIRECTORY")
    key = (Path(credentials) / "link.key").read_bytes() if credentials else None
    if key is not None and len(key) != 32:
        raise ValueError("invalid link credential")
    db.execute(LINK_TABLE)
    db.execute("CREATE INDEX IF NOT EXISTS by_peer ON socket_samples(peer,start_ms)")
    previous = None
    minute = None
    totals = {}
    while True:
        started = time.monotonic()
        try:
            samples = {}
            start = time.time_ns() // 1_000_000
            current = sample(ranges, key, samples)
            if key or minute != start // 60000 * 60:
                save_samples(db, start, time.time_ns() // 1_000_000, samples.values(),
                             prune=minute != start // 60000 * 60)
        except (ValueError, IndexError, subprocess.SubprocessError, OSError):
            previous = None
            print("TCP sample unavailable", file=sys.stderr)
        else:
            now = int(time.time()) // 60 * 60
            if now != minute:
                if totals:
                    publish(db, minute, totals)
                minute, totals = now, {}
            if previous is not None:
                for peer, values in deltas(previous, current).items():
                    totals.setdefault(peer, Counter()).update(values)
            previous = current
        time.sleep(max(0, (1 if key else INTERVAL) - (time.monotonic() - started)))


if __name__ == "__main__":
    main()
