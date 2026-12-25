"""Sample the host HTTPS listener. Persist only closed-minute counter deltas."""
import ipaddress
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


def sockets(lines, ranges):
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


def sample(ranges):
    output = subprocess.check_output(["ss", "-HntieO", "state", "established", "sport = :443"],
                                     text=True, timeout=3, stderr=subprocess.DEVNULL)
    return sockets(output.splitlines(), ranges)


def main():
    check_support()
    ranges = peer_ranges(Path(__file__).with_name("diagnostics-http.conf").read_text())
    db = sqlite3.connect(sys.argv[1])
    db.execute(TABLE)
    previous = None
    minute = None
    totals = {}
    while True:
        started = time.monotonic()
        try:
            current = sample(ranges)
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
        time.sleep(max(0, INTERVAL - (time.monotonic() - started)))


if __name__ == "__main__":
    main()
