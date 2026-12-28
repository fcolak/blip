#!/usr/bin/env python3
"""Compare blip results with packet captures taken at the receivers.

usage: compare.py results.json failure-index test=capture.pcap ...

The capture side does not use blip code. A flow is affected when sequence numbers
are missing. Its outage is the longest time between the two packets around a
hole, minus one interval. Failover and recovery are not told apart, so the
larger of the two is compared.
"""
import collections, json, struct, sys

res = json.load(open(sys.argv[1]))["results"]
tests = dict(a.split("=") for a in sys.argv[3:])
res = [r for r in res if r["test"] in tests]
res = res[int(sys.argv[2]) * len(tests):][:len(tests)]
bad = 0
for r in res:
    d = open(tests[r["test"]], "rb").read()
    assert d[:4] == b"\xd4\xc3\xb2\xa1", "expects a little-endian pcap with microseconds"
    at, pos = collections.defaultdict(list), 24
    while pos + 16 <= len(d):
        s, us, n, _ = struct.unpack("<IIII", d[pos:pos + 16])
        ip = d[pos + 16 + 14:pos + 16 + n]
        pos += 16 + n
        udp = ip[(ip[0] & 15) * 4:]
        at[struct.unpack(">H", udp[:2])[0]].append((s * 1000 + us / 1000, struct.unpack(">I", udp[24:28])[0]))
    worst = affected = 0
    for f in r["flows"]:
        if f["failover_ms"] is None or f["recovery_ms"] is None:
            print(r["test"], f["src_port"], "not recovered, skipped"); continue
        t = at[f["src_port"]]
        gap = max((b[0] - a[0] - r["interval_ms"] for a, b in zip(t, t[1:]) if b[1] != a[1] + 1), default=0)
        blip = max(f["failover_ms"], f["recovery_ms"])
        affected += any(b[1] != a[1] + 1 for a, b in zip(t, t[1:]))
        worst = max(worst, abs(gap - blip))
        if abs(gap - blip) > r["interval_ms"]:
            bad += 1; print(r["test"], f["src_port"], "capture %.1f ms, blip %.1f ms" % (gap, blip))
    n = sum(f["lost"] + f["recovery_lost"] > 0 for f in r["flows"])
    print("%s: largest difference %.1f ms; affected flows: capture %d, blip %d" % (r["test"], worst, affected, n))
    bad += affected != n
sys.exit(bad > 0)
