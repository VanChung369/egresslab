#!/usr/bin/env python3
"""Two endpoints of two profiles in one runtime, tested at the same time.

Every request must leave through its own endpoint's SOCKS5 listener and come out at its own profile's
reserved address. Standard library only, so it runs on macOS, Linux and Windows. It starts and stops
nothing and changes no reservation: both holds and both serve-endpoint processes must already exist.
Neither the public addresses nor the credentials are written to the CSV or printed.
"""

import argparse
import concurrent.futures
import csv
import ipaddress
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time
from datetime import datetime, timezone

SOURCES = (
    "https://api4.ipify.org",
    "https://ifconfig.co/ip",
)

HEX = re.compile(r"^[0-9a-f]+$")
LISTEN = re.compile(r"^127\.0\.0\.1:(\d+)$")
PROXY_ENV = ("ALL_PROXY", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "all_proxy", "https_proxy", "http_proxy", "no_proxy")


class SmokeFailure(Exception):
    pass


def controller(binary, *args):
    result = subprocess.run([binary, *args], capture_output=True, text=True, timeout=120)
    if result.returncode != 0:
        raise SmokeFailure(f"Controller operation failed: {args[0]}")

    return json.loads(result.stdout)


def read_hold(holds, profile_id):
    found = [r for r in holds["reservations"] if r["owner"]["profile_id"] == profile_id]
    if len(found) != 1:
        raise SmokeFailure(f"Expected exactly one reservation for {profile_id}, found {len(found)}")

    return found[0]


def check_ownership(a, b):
    owner_a, owner_b = a["owner"], b["owner"]
    checks = {
        "same runtime": owner_a["runtime_id"] == owner_b["runtime_id"],
        "same helper epoch": owner_a["helper_epoch"] == owner_b["helper_epoch"],
        "different namespaces": owner_a["namespace"] != owner_b["namespace"],
        "different generations": owner_a["tunnel_generation"] != owner_b["tunnel_generation"],
        "different addresses": ipaddress.ip_address(a["ipv4"]) != ipaddress.ip_address(b["ipv4"]),
    }

    for name, ok in checks.items():
        print(f"  {name}: {'yes' if ok else 'NO'}")

    if not all(checks.values()):
        raise SmokeFailure("Invalid dual-tunnel ownership")


def check_credentials(c):
    match = LISTEN.match(c.get("listen", ""))
    if c.get("protocol") != "socks5" or not match or not HEX.match(c.get("username", "")) or \
            not HEX.match(c.get("password", "")):
        raise SmokeFailure(f"Unexpected endpoint configuration: {c.get('endpoint_id')}")

    return match.group(1)


def curl_env():
    env = dict(os.environ)
    for name in PROXY_ENV:
        env.pop(name, None)

    return env


def request(curl, credentials, url, timeout):
    # The credentials reach curl on stdin, never in its arguments; -q skips the user's .curlrc.
    config = (
        f'proxy = "socks5h://{credentials["listen"]}"\n'
        f'proxy-user = "{credentials["username"]}:{credentials["password"]}"\n'
        'noproxy = ""\n'
    )

    result = subprocess.run(
        [curl, "-q", "--config", "-", "--ipv4", "--silent", "--max-time", str(timeout),
         "--write-out", r"\n%{http_code} %{remote_ip} %{remote_port}", url],
        input=config, capture_output=True, text=True, timeout=timeout + 15, env=curl_env(),
    )

    lines = result.stdout.splitlines()
    if result.returncode != 0 or len(lines) < 2:
        return result.returncode, None, None

    return result.returncode, lines[-1].split(), "\n".join(lines[:-1]).strip()


def classify(meta, body, port, expected):
    if meta is None or len(meta) != 3 or meta[0] != "200":
        return "failed"

    # Anything but the endpoint's own listener means curl did not go through it.
    if meta[1] != "127.0.0.1" or meta[2] != port:
        return "unexpected-transport"

    try:
        observed = ipaddress.ip_address(body)
    except ValueError:
        return "failed"

    return "match" if observed == expected else "mismatch"


def worker(label, curl, credentials, port, expected, rounds, sources, gap, timeout, stop):
    results = []

    for i in range(rounds):
        if stop.is_set():
            break

        url = sources[i % len(sources)]
        started = datetime.now(timezone.utc)
        clock = time.monotonic()

        try:
            exit_code, meta, body = request(curl, credentials, url, timeout)
        except subprocess.TimeoutExpired:
            exit_code, meta, body = -1, None, None

        result = classify(meta, body, port, expected)

        results.append({
            "profile": label,
            "round": i + 1,
            "source": url,
            "result": result,
            "started": started,
            "ended": datetime.now(timezone.utc),
            "seconds": round(time.monotonic() - clock, 3),
            "curl_exit": exit_code,
        })

        print(f"  {label} round {i + 1:3d}: {result:20s} {results[-1]['seconds']:7.3f} s", flush=True)

        if result in ("mismatch", "unexpected-transport"):
            stop.set()
            break

        if i + 1 < rounds:
            stop.wait(gap)

    return results


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--controller", required=True, help="path to egresslab-controller-lab")
    parser.add_argument("--profile-a", required=True)
    parser.add_argument("--profile-b", required=True)
    parser.add_argument("--endpoint-a", required=True)
    parser.add_argument("--endpoint-b", required=True)
    parser.add_argument("--rounds", type=int, default=20)
    parser.add_argument("--gap", type=float, default=5.0, help="seconds between one profile's requests")
    parser.add_argument("--timeout", type=int, default=60, help="seconds per request")
    parser.add_argument("--source", action="append", dest="sources", help="address echo URL (repeatable)")
    parser.add_argument("--out", default=None, help="CSV path; default in the temporary directory")
    args = parser.parse_args()

    if not 2 <= args.rounds <= 100:
        parser.error("--rounds must be 2-100")

    if args.profile_a == args.profile_b or args.endpoint_a == args.endpoint_b:
        parser.error("two distinct profiles and endpoints are required")

    curl = shutil.which("curl")
    if curl is None:
        raise SmokeFailure("curl not found")

    sources = tuple(args.sources) if args.sources else SOURCES
    out = args.out or os.path.join(tempfile.gettempdir(),
                                   f"dual-tunnel-smoke-{datetime.now().strftime('%Y%m%d-%H%M%S')}.csv")

    print("Holds before:")
    before = controller(args.controller, "list-reservations")
    a = read_hold(before, args.profile_a)
    b = read_hold(before, args.profile_b)
    check_ownership(a, b)

    credentials_a = controller(args.controller, "endpoint-credentials", args.endpoint_a)
    credentials_b = controller(args.controller, "endpoint-credentials", args.endpoint_b)

    if credentials_a["listen"] == credentials_b["listen"]:
        raise SmokeFailure("Endpoints share a listener")

    port_a, port_b = check_credentials(credentials_a), check_credentials(credentials_b)

    stop = threading.Event()
    jobs = (
        ("A", credentials_a, port_a, ipaddress.ip_address(a["ipv4"])),
        ("B", credentials_b, port_b, ipaddress.ip_address(b["ipv4"])),
    )

    print(f"Requests: {args.rounds} per profile, at the same time")
    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
        futures = [pool.submit(worker, label, curl, c, port, expected, args.rounds, sources, args.gap, args.timeout, stop)
                   for label, c, port, expected in jobs]
        results = [row for future in futures for row in future.result()]

    with open(out, "w", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=list(results[0]) if results else ["profile"])
        writer.writeheader()
        for row in results:
            writer.writerow({**row, "started": row["started"].isoformat(), "ended": row["ended"].isoformat()})

    print(f"Results: {out}")

    for label in ("A", "B"):
        rows = [r for r in results if r["profile"] == label]
        counts = {k: sum(1 for r in rows if r["result"] == k) for k in ("match", "mismatch", "unexpected-transport", "failed")}
        print(f"  {label}: {len(rows)} requests, " + ", ".join(f"{k} {v}" for k, v in counts.items()))

    if any(r["result"] in ("mismatch", "unexpected-transport") for r in results):
        raise SmokeFailure("Isolation validation failed")

    if len(results) != 2 * args.rounds or any(r["result"] != "match" for r in results):
        raise SmokeFailure("Not all requests matched their reservations")

    overlap = any(ra["started"] < rb["ended"] and rb["started"] < ra["ended"]
                  for ra in results if ra["profile"] == "A"
                  for rb in results if rb["profile"] == "B")
    print(f"  requests overlapped: {'yes' if overlap else 'NO'}")
    if not overlap:
        raise SmokeFailure("Requests did not overlap")

    after = controller(args.controller, "list-reservations")
    for original in (a, b):
        current = read_hold(after, original["owner"]["profile_id"])
        if (current["id"], current["ipv4"], current["owner"]["tunnel_generation"], current["owner"]["helper_epoch"]) != \
                (original["id"], original["ipv4"], original["owner"]["tunnel_generation"], original["owner"]["helper_epoch"]):
            raise SmokeFailure("Reservation changed during validation")

    print("  reservations unchanged: yes")
    print("PASS: dual-tunnel public IP validation")


if __name__ == "__main__":
    try:
        main()
    except SmokeFailure as e:
        print(f"FAIL: {e}", file=sys.stderr)
        sys.exit(1)
