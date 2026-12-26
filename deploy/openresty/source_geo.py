"""Offline ip2region v3 and IPtoASN range lookups. No visitor addresses leave the host."""
import gzip
import mmap
import os
import re
import socket
import struct
from functools import lru_cache
from pathlib import Path

# Family byte keeps IPv4 and IPv6 ranges disjoint in the sorted index.
ASN = struct.Struct(">17s17sI96s")


def packed(text):
    family = socket.AF_INET6 if ":" in text else socket.AF_INET
    return socket.inet_pton(family, text)


def index_asn(directory):
    """Build once per IPtoASN dataset refresh, before publishing atomically."""
    tmp = directory / "asn.tmp"
    try:
        with gzip.open(directory / "asn.gz", "rt", encoding="utf8") as source, tmp.open("wb") as target:
            previous = b""
            for line in source:
                lo, hi, number, _, org = line.rstrip("\n").split("\t", 4)
                start, end = packed(lo), packed(hi)
                a = bytes([len(start)]) + start.ljust(16, b"\0")
                b = bytes([len(end)]) + end.ljust(16, b"\0")
                if a <= previous or b < a:
                    raise ValueError("Unsorted IPtoASN dataset")
                previous = b
                if number != "0":
                    target.write(ASN.pack(a, b, int(number), org.encode()))
            if not target.tell():
                raise ValueError("Empty ASN database")
        os.replace(tmp, directory / "asn.bin")
    finally:
        tmp.unlink(missing_ok=True)


def mapped(path):
    with path.open("rb") as f:
        return mmap.mmap(f.fileno(), 0, access=mmap.ACCESS_READ)


def region(db, address):
    # The vector index is selected by the high 16 network bits. Only IPv4
    # segment endpoints use little-endian encoding in XDB.
    start, end = struct.unpack_from("<II", db, 256 + int.from_bytes(address[:2], "big") * 8)
    width = len(address)
    stride = width * 2 + 6
    while start and start <= end:
        pos = start + (end - start) // stride // 2 * stride
        lo = db[pos:pos + width]
        hi = db[pos + width:pos + 2 * width]
        if width == 4:
            lo, hi = lo[::-1], hi[::-1]
        if address < lo:
            end = pos - stride
        elif address > hi:
            start = pos + stride
        else:
            size, offset = struct.unpack_from("<HI", db, pos + 2 * width)
            fields = db[offset:offset + size].decode().split("|")
            if len(fields) == 5:
                return tuple(v[:80] if v != "0" else "" for v in fields)
            break
    return ("",) * 5


def network(db, address):
    needle = bytes([len(address)]) + address.ljust(16, b"\0")
    left, right = 0, len(db) // ASN.size - 1
    while left <= right:
        mid = (left + right) // 2
        lo, hi, number, org = ASN.unpack_from(db, mid * ASN.size)
        if needle < lo:
            right = mid - 1
        elif needle > hi:
            left = mid + 1
        else:
            return number, org.rstrip(b"\0").decode(errors="ignore")
    return 0, ""


def classify(isp, org):
    # Heuristic only. An ISP brand alone cannot distinguish mobile from fixed access.
    label = (isp + " " + org).lower()
    if re.search("教育网|教育和科研|cernet|university|academic", label):
        return "education"
    if re.search("hosting|datacenter|data center|cloud|amazon|linode|digitalocean|vultr|ovh|微软|阿里云|腾讯云", label):
        return "hosting"
    if re.search("电信|联通|移动|广电|telecom|unicom|mobile|broadband|comcast|softbank", label):
        return "carrier"
    return "unknown"


class Lookup:
    def __init__(self, directory: Path):
        self.asn = mapped(directory / "asn.bin")
        self.xdb = {}
        for version in (4, 6):
            db = mapped(directory / f"ip2region_v{version}.xdb")
            if db[:2] != b"\x03\x00" or db[16] != version or db[18] != 4:
                raise ValueError("Unsupported XDB format")
            self.xdb[version] = db

    @lru_cache(maxsize=8192)
    def locate(self, address):
        if not address:
            return ("", "", "", "", 0, "unknown", 0)
        country, province, city, isp, iso = region(self.xdb[address.version], address.packed)
        number, org = network(self.asn, address.packed)
        return (iso or country, province, city, isp or org, number, classify(isp, org), address.version)


if __name__ == "__main__":
    import sys
    index_asn(Path(sys.argv[1]))
