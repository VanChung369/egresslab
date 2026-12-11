#!/usr/bin/env python3
"""Judge a kc_release.sh results directory; exit 1 unless every check passes.
usage: kc_verdict.py OUT_DIR RUNS_DIR
"""
import json, sys
from pathlib import Path

HANDSHAKE_REFUSALS = ("no_secret", "wrong_secret", "refused_destination", "mtls_no_cert", "mtls_wrong_ca")
RETRIED_REFUSALS = ("untrusted_ca", "expired", "wrong_name", "no_trust_anchor", "dead_relay_closed", "dead_relay_silent")
STORM = {"one_datagram": 1, "burst": 10, "periodic_every_5s": 6}
# The amd64 run made 5 connections (doubling gaps from 0.4 s) and 3 for the silent relay; a loop makes many more.
MAX_CONNECTIONS = 8
STOPS = 38


def last_json(path):
    text, dec, found, i = path.read_text(errors="replace"), json.JSONDecoder(), None, 0
    while (i := text.find("{", i)) >= 0:
        try:
            found, i = dec.raw_decode(text, i)
        except ValueError:
            i += 1
    return found or {}


def stops(node):
    if isinstance(node, dict):
        for k, v in node.items():
            if k.endswith("_stop") and isinstance(v, dict):
                yield v.get("rc")
            else:
                yield from stops(v)
    elif isinstance(node, list):
        for v in node:
            yield from stops(v)


def checks(out, runs):
    codes = dict(line.split() for line in (out / "exit-codes.txt").read_text().splitlines())
    yield "every script exited 0", len(codes) == 5 and set(codes.values()) == {"0"}
    m = last_json(out / "matrix.txt")
    yield "matrix 15 of 15", len(m.get("summary", {})) == 15 and all(c[1] for c in m["summary"].values())
    yield "matrix: no secret, nothing left", m.get("secret_in_logs") == 0 and m.get("leftover") == []
    report = json.loads((runs / "matrix" / "report.json").read_text())
    sizes = report["measurements"]["datagram_sizes_20_each"]
    integrity = list(sizes.values()) + [report["measurements"]["random_2000"]]
    yield "matrix: no datagram corrupted or lost", len(sizes) > 0 and all(
        x["ok"] > 0 and x["corrupt"] == 0 and x["lost"] == 0 for x in integrity)
    s = last_json(out / "storm.txt")
    for case, n in STORM.items():
        c = s.get(case, {})
        fds = {w["client_fds"] for w in c.get("windows", [])}
        yield f"storm {case}: {n} handshakes, steady descriptors", (
            c.get("totals") == {"handshake_errors": n, "new_udp_connections": n}
            and c.get("echo_refused_port") == 0 and len(fds) == 1)
    k = last_json(out / "concurrent.txt")
    yield "concurrent: as expected, one failed handshake per refused datagram", (
        k.get("as_expected") is True and k.get("refused_handshake_errors") == k.get("refused_datagrams") > 0)
    leak = last_json(out / "leak.txt").get("verdicts", {})
    yield "leak PASS at four levels", sorted(leak) == ["DEBUG", "INFO", "TRACE", "WARN"] and set(leak.values()) == {"PASS"}
    causes = last_json(out / "causes.txt").get("matrix", {})
    yield "causes: one attempt per datagram on handshake refusals", all(
        causes.get(c, {}).get("new_udp_connections") == causes.get(c, {}).get("handshake_errors") == 16
        for c in HANDSHAKE_REFUSALS)
    yield "causes: one UDP connection on TLS failures and dead relays", all(
        causes.get(c, {}).get("new_udp_connections") == 1 for c in RETRIED_REFUSALS)
    tries = {c: (runs / "matrix" / "logs" / f"{c}-client.log").read_text(errors="replace").count("Opening TCP connection")
             for c in RETRIED_REFUSALS}
    yield f"retries bounded on TLS failures and dead relays {sorted(set(tries.values()))}", all(
        1 <= n <= MAX_CONNECTIONS for n in tries.values())
    rcs = list(stops(report)) + [rc for n in ("storm", "concurrent") for rc in stops(last_json(out / f"{n}.txt"))]
    yield f"{len(rcs)} recorded stops, all by SIGTERM", len(rcs) == STOPS and set(rcs) == {-15}


def main():
    ok = True
    for name, passed in checks(Path(sys.argv[1]), Path(sys.argv[2])):
        print(("PASS " if passed else "FAIL ") + name)
        ok = ok and passed
    print("VERDICT", "PASS" if ok else "FAIL")
    sys.exit(0 if ok else 1)


if __name__ == "__main__":
    main()
