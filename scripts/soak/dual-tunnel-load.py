#!/usr/bin/env python3
"""Load two prepared tunnels with concurrent HTTPS downloads through their SOCKS5 endpoints.

Each round starts every client at once, each with its own curl process and HTTPS
connection. Requests to the echo services check each profile's egress before and after the load (the
download URL never serves as one), and the reservations, ownership and endpoint credentials must be
unchanged at the end. The CSV and summary hold no credentials, URL or public address. It starts, stops
and changes nothing. Each row keeps curl's local port, which an endpoint's EGRESSLAB_TRACE_CLOSE=1
trace names. The planned total must fit --budget-mib. --connection-close is a diagnostic mode: HTTP/1.1
with "Connection: close", so the destination closes after the response.

--controlled targets controlled-origin/main.go at EGRESSLAB_BENCH_ORIGIN, with the token from
EGRESSLAB_BENCH_TOKEN, which reaches curl on stdin only. The summary gets the HMAC peer tag each
profile's reserved address must show at the origin (verify-controlled-origin.py).
"""

import argparse
import concurrent.futures
import csv
import datetime
import hashlib
import hmac
import ipaddress
import json
import math
import os
import re
import runpy
import shutil
import subprocess
import sys
import threading
import time
import uuid
from pathlib import Path
from urllib.parse import urlsplit

HERE = Path(__file__).parent

multi = runpy.run_path(str(HERE / "multi-tunnel-smoke.py"))

smoke = multi["smoke"]
SmokeFailure = multi["SmokeFailure"]
require = multi["require"]
controller = multi["controller"]
read_holds = multi["read_holds"]
read_hold = multi["read_hold"]
check_credentials = multi["check_credentials"]
check_ownership = multi["check_ownership"]
verify_snapshot = multi["verify_snapshot"]
common_overlap = multi["common_overlap"]

MAX_STREAMS = 32
MAX_PER_PROFILE = 24
LABELS = ("A", "B")
RESULTS = ("ok", "incomplete", "unexpected-transport", "failed")
FIELDS = (
    "profile",
    "round",
    "client",
    "local_port",
    "http_version",
    "result",
    "curl_exit",
    "http_code",
    "bytes",
    "connect_s",
    "tls_ready_s",
    "ttfb_s",
    "total_s",
    "started_mono",
    "ended_mono",
    "started_utc",
    "ended_utc",
    "request_id",
)
WRITE_OUT = (
    "%{http_code}|%{remote_ip}|%{remote_port}|%{size_download}|%{time_connect}|%{time_appconnect}|"
    "%{time_starttransfer}|%{time_total}|%{local_port}|%{http_version}"
)
MIB = 1024 * 1024
CONTROLLED_SIZES = (65536, 262144)


def parse_layout(value):
    """A:B clients per round; at most 24 for one profile and 32 in all, the helper's two-slot shares."""
    try:
        a, b = (int(part) for part in value.split(":"))
    except ValueError:
        raise argparse.ArgumentTypeError("Layout must be A:B")

    if min(a, b) < 1 or max(a, b) > MAX_PER_PROFILE or a + b > MAX_STREAMS:
        raise argparse.ArgumentTypeError(
            f"Layout needs 1-{MAX_PER_PROFILE} clients per profile and at most {MAX_STREAMS} in all"
        )

    return a, b


def validate_url(url):
    try:
        parts = urlsplit(url)
        _ = parts.port
    except ValueError:
        raise SmokeFailure("Invalid download URL")

    require(
        parts.scheme == "https"
        and parts.hostname
        and parts.username is None
        and parts.password is None
        and not parts.fragment,
        "The download URL must be HTTPS, without credentials",
    )

    echo_hosts = {urlsplit(source).hostname for source in smoke["SOURCES"]}
    require(
        parts.hostname not in echo_hosts,
        "An address echo service is not a download target",
    )


def controlled_mode(origin, url, expected_bytes):
    """The mode of a controlled-origin URL, which must be origin/{mode}/{expected_bytes} and nothing else."""
    try:
        parts = urlsplit(origin)
        _ = parts.port
    except ValueError:
        raise SmokeFailure("Invalid benchmark origin")

    require(
        parts.scheme == "https"
        and parts.hostname
        and not parts.path
        and not parts.query
        and not parts.fragment
        and parts.username is None,
        "The benchmark origin must be https://host[:port] only",
    )
    require(url.startswith(origin + "/"), "URL is not the approved benchmark origin")

    match = re.fullmatch(r"/(close|hold|delay)/(\d+)", url[len(origin) :])
    require(
        match is not None
        and int(match.group(2)) in CONTROLLED_SIZES
        and match.group(2) == str(expected_bytes),
        "The controlled URL must be /close, /hold or /delay with --bytes 65536 or 262144",
    )

    return match.group(1)


def peer_fingerprint(token, address):
    """Must match peerFingerprint in controlled-origin/main.go."""
    message = (
        "egresslab-origin-peer-v1:" + str(ipaddress.IPv4Address(address))
    ).encode()

    return hmac.new(token.encode(), message, hashlib.sha256).hexdigest()


def parse_download(exit_code, output, port, expected_bytes):
    result = {
        "result": "failed",
        "curl_exit": exit_code,
        "http_code": "000",
        "bytes": 0,
        "connect_s": None,
        "tls_ready_s": None,
        "ttfb_s": None,
        "total_s": None,
        "local_port": None,
        "http_version": None,
    }

    parts = output.strip().split("|")

    if len(parts) != 10:
        return result

    http, remote, remote_port, size, *timings, local_port, http_version = parts
    result["http_code"] = http

    if local_port.isdigit() and 0 < int(local_port) < 65536:
        result["local_port"] = int(local_port)

    if http_version in ("1", "1.0", "1.1", "2", "3"):
        result["http_version"] = http_version

    try:
        size = int(size)
        values = list(map(float, timings))

        if size < 0 or any(not math.isfinite(v) or v < 0 for v in values):
            return result
    except ValueError:
        return result

    result.update(
        {
            "bytes": size,
            "connect_s": values[0],
            "tls_ready_s": values[1],
            "ttfb_s": values[2],
            "total_s": values[3],
        }
    )

    # Anything but the endpoint's own listener means curl did not go through it.
    if remote and (remote != "127.0.0.1" or remote_port != port):
        result["result"] = "unexpected-transport"
    elif http == "200" and remote and size != expected_bytes:
        result["result"] = "incomplete"
    elif exit_code == 0 and http == "200" and remote:
        result["result"] = "ok"

    return result


def proxy_config(credentials):
    return (
        f'proxy = "socks5h://{credentials["listen"]}"\n'
        f'proxy-user = "{credentials["username"]}:{credentials["password"]}"\n'
        'noproxy = ""\n'
    )


def download(
    curl,
    credentials,
    port,
    url,
    expected_bytes,
    rate_kib,
    timeout,
    connection_close=False,
    token=None,
    request_id=None,
    cacert=None,
):
    # The credentials and the token reach curl on stdin, never in its arguments; -q skips the user's .curlrc.
    command = [
        curl,
        "-q",
        "--config",
        "-",
        "--ipv4",
        "--silent",
        "--proto",
        "=https",
        "--output",
        os.devnull,
        "--max-time",
        str(timeout),
        "--max-filesize",
        str(expected_bytes),
        "--write-out",
        WRITE_OUT,
    ]

    if rate_kib:
        command += ["--limit-rate", f"{rate_kib}k"]

    if connection_close:
        command += ["--http1.1", "--header", "Connection: close"]

    config = proxy_config(credentials)
    env = smoke["curl_env"]()
    env.pop("EGRESSLAB_BENCH_TOKEN", None)
    env.pop("SSLKEYLOGFILE", None)  # it would write the session keys to disk

    if cacert is not None:
        # A test origin's own CA has no revocation point, which Schannel refuses unless told best effort.
        command += ["--cacert", cacert, "--ssl-revoke-best-effort"]

    if token is not None:
        command += ["--http1.1"]
        config += (
            f'header = "X-EgressLab-Benchmark-Token: {token}"\n'
            f'header = "X-EgressLab-Benchmark-ID: {request_id}"\n'
        )

    try:
        completed = subprocess.run(
            [*command, "--url", url],
            input=config,
            capture_output=True,
            text=True,
            timeout=timeout + 15,
            env=env,
        )
    except subprocess.TimeoutExpired:
        return parse_download(-1, "", port, expected_bytes)

    return parse_download(completed.returncode, completed.stdout, port, expected_bytes)


def utc_now():
    return datetime.datetime.now(datetime.timezone.utc).isoformat(
        timespec="milliseconds"
    )


def fetch(
    curl,
    job,
    round_number,
    client,
    url,
    expected_bytes,
    rate_kib,
    timeout,
    barrier,
    connection_close=False,
    token=None,
    cacert=None,
):
    label, credentials, port = job

    request_id = uuid.uuid4().hex if token else ""

    barrier.wait(timeout=30)

    started_utc, started = utc_now(), time.monotonic()

    if token:
        result = download(
            curl,
            credentials,
            port,
            url,
            expected_bytes,
            rate_kib,
            timeout,
            connection_close,
            token,
            request_id,
            cacert=cacert,
        )
    else:
        result = download(
            curl,
            credentials,
            port,
            url,
            expected_bytes,
            rate_kib,
            timeout,
            connection_close,
        )

    ended, ended_utc = time.monotonic(), utc_now()

    result["request_id"] = request_id

    result.update(
        {
            "profile": label,
            "round": round_number,
            "client": client,
            "started_mono": started,
            "ended_mono": ended,
            "started_utc": started_utc,
            "ended_utc": ended_utc,
        }
    )

    return result


def verify_egress(curl, credentials, ports, holds, timeout):
    for i, hold in enumerate(holds):
        expected = ipaddress.IPv4Address(hold["ipv4"])

        for source in smoke["SOURCES"]:
            try:
                _, meta, body = smoke["request"](
                    curl,
                    credentials[i],
                    source,
                    timeout,
                )
            except subprocess.TimeoutExpired:
                meta, body = None, None

            result = smoke["classify"](meta, body, ports[i], expected)

            require(
                result == "match",
                f"Profile {i + 1}: egress check {result}",
            )


def percentile(values, p):
    if not values:
        return None

    ordered = sorted(values)

    return round(
        ordered[max(0, math.ceil(len(ordered) * p) - 1)],
        4,
    )


def latency_stats(rows, field):
    values = [row[field] for row in rows if row[field] is not None]

    return {
        "n": len(values),
        "p50": percentile(values, 0.50),
        "p95": percentile(values, 0.95),
        "p99": percentile(values, 0.99),
        "max": max(values) if values else None,
    }


def peak_inflight(rows):
    events = []

    for row in rows:
        events.append((row["started_mono"], 1))
        events.append((row["ended_mono"], -1))

    active = peak = 0

    # At the same instant an end sorts before a start, so touching requests do not overlap.
    for _, change in sorted(events):
        active += change
        peak = max(peak, active)

    return peak


def peak_established(rows):
    """Requests at once from TLS ready to their end: streams the helper admitted, as the client saw them."""
    established = [
        {
            "started_mono": row["started_mono"] + row["tls_ready_s"],
            "ended_mono": row["ended_mono"],
        }
        for row in rows
        if row["tls_ready_s"]
    ]

    return peak_inflight(established)


def throughput_mbps(rows):
    if not rows:
        return None

    elapsed = max(row["ended_mono"] for row in rows) - min(
        row["started_mono"] for row in rows
    )

    return (
        round(sum(row["bytes"] for row in rows) * 8 / elapsed / 1e6, 3)
        if elapsed > 0
        else None
    )


def count_results(rows):
    return {k: sum(1 for row in rows if row["result"] == k) for k in RESULTS}


def summarize(rows, layout, rounds):
    profiles = {}

    for label, clients in zip(LABELS, layout):
        mine = [row for row in rows if row["profile"] == label]
        ok = [row for row in mine if row["result"] == "ok"]

        profiles[label] = {
            "clients": clients,
            "requests": len(mine),
            "results": count_results(mine),
            **{
                field: latency_stats(ok, field)
                for field in ("connect_s", "tls_ready_s", "ttfb_s", "total_s")
            },
            "request_mbps": latency_stats(
                [
                    {"v": row["bytes"] * 8 / row["total_s"] / 1e6}
                    for row in ok
                    if row["total_s"]
                ],
                "v",
            ),
        }

    by_round = []

    for n in range(1, rounds + 1):
        batch = [row for row in rows if row["round"] == n]
        by_round.append(
            {
                "round": n,
                "requested": len(batch),
                "ok": sum(1 for row in batch if row["result"] == "ok"),
                "all_in_flight_at_once": common_overlap(batch),
                "peak_in_flight": peak_inflight(batch),
                "peak_established": peak_established(batch),
                "throughput_mbps": throughput_mbps(
                    [row for row in batch if row["result"] == "ok"]
                ),
            }
        )

    return {
        "profiles": profiles,
        "rounds": by_round,
        "results": count_results(rows),
        "peak_in_flight": max((r["peak_in_flight"] for r in by_round), default=0),
        "peak_established": max((r["peak_established"] for r in by_round), default=0),
    }


def write_rows(writer, rows):
    for row in rows:
        writer.writerow({field: row[field] for field in FIELDS})


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--controller", required=True)
    runtime = parser.add_mutually_exclusive_group()
    runtime.add_argument(
        "--lima-instance", help="Lima instance (macOS); egresslab by default"
    )
    runtime.add_argument("--wsl-distro", help="WSL2 distribution (Windows)")
    parser.add_argument("--target", nargs=2, action="append", required=True)
    workload = parser.add_mutually_exclusive_group(required=True)
    workload.add_argument("--layout", type=parse_layout)
    workload.add_argument(
        "--single-clients", type=int, help="Clients on one direct Double-hop profile"
    )
    parser.add_argument("--url", required=True)
    parser.add_argument("--bytes", type=int, default=262144)
    parser.add_argument("--rate-kib", type=int, default=32)
    parser.add_argument("--rounds", type=int, default=3)
    parser.add_argument("--gap", type=float, default=1)
    parser.add_argument("--timeout", type=int, default=90)
    parser.add_argument("--budget-mib", type=int, default=64)
    parser.add_argument("--connection-close", action="store_true")
    parser.add_argument(
        "--controlled",
        action="store_true",
        help="the controlled origin at EGRESSLAB_BENCH_ORIGIN",
    )
    parser.add_argument(
        "--origin-cacert",
        help="with --controlled: the origin's own CA certificate (PEM), the only one "
        "curl then trusts, for a test origin without a public certificate",
    )
    parser.add_argument("--out", required=True)
    args = parser.parse_args()

    # Out of this process's environment at once, so no child inherits it.
    token = os.environ.pop("EGRESSLAB_BENCH_TOKEN", "")

    single = args.single_clients is not None
    if single:
        require(
            1 <= args.single_clients <= MAX_PER_PROFILE,
            "Single Double-hop workload needs 1-24 clients",
        )
        args.layout = (args.single_clients,)
    labels = LABELS[: len(args.layout)]
    require(
        len(args.target) == len(labels),
        "Expected one target" if single else "Expected two targets",
    )

    validate_url(args.url)

    mode = None

    if args.controlled:
        require(
            re.fullmatch(r"[0-9a-f]{64}", token) is not None, "Invalid benchmark token"
        )
        mode = controlled_mode(
            os.environ.get("EGRESSLAB_BENCH_ORIGIN", "").rstrip("/"),
            args.url,
            args.bytes,
        )
    else:
        token = None

    cacert, cacert_sha256 = None, None

    if args.origin_cacert is not None:
        require(args.controlled, "--origin-cacert needs --controlled")

        try:
            raw = Path(args.origin_cacert).read_bytes()
            pem = raw.decode("ascii")
        except (OSError, UnicodeDecodeError):
            raise SmokeFailure("Cannot read the origin CA certificate")

        require(
            "-----BEGIN CERTIFICATE-----" in pem and "PRIVATE KEY" not in pem,
            "The origin CA file must hold certificates only",
        )
        cacert = str(Path(args.origin_cacert).resolve())
        cacert_sha256 = hashlib.sha256(raw).hexdigest()[:16]

    profiles = [target[0] for target in args.target]
    endpoints = [target[1] for target in args.target]

    require(len(set(profiles)) == len(labels), "Duplicate profile")
    require(len(set(endpoints)) == len(labels), "Duplicate endpoint")
    require(1 <= args.rounds <= 100, "Invalid rounds")
    require(0 <= args.gap <= 60, "Invalid gap")
    require(10 <= args.timeout <= 120, "Invalid timeout")
    require(
        65536 <= args.bytes <= 8 * 1024 * 1024,
        "Invalid byte count",
    )
    require(0 <= args.rate_kib <= 102400, "Invalid rate")
    require(1 <= args.budget_mib <= 4096, "Invalid budget")
    require(args.wsl_distro != "" and args.lima_instance != "", "Empty runtime name")

    planned = args.rounds * sum(args.layout) * args.bytes
    require(
        planned <= args.budget_mib * MIB,
        f"The run plans {planned / MIB:g} MiB, over the {args.budget_mib} MiB budget",
    )

    curl = shutil.which("curl")
    require(curl is not None, "curl not found")

    out = Path(args.out)

    try:
        out.mkdir(mode=0o700)
    except FileExistsError:
        raise SmokeFailure("The output directory already exists")

    if args.wsl_distro is not None:
        options = ["-runtime", "wsl", "-wsl-distro", args.wsl_distro]
    else:
        options = [
            "-runtime",
            "lima",
            "-lima-instance",
            args.lima_instance or "egresslab",
        ]

    clients = dict(zip(labels, args.layout))

    for label, profile, endpoint in zip(labels, profiles, endpoints):
        print(f"  {label}: {profile} through {endpoint}, {clients[label]} client(s)")

    print("Holds before:")
    before = read_holds(args.controller)
    holds = [read_hold(before, profile) for profile in profiles]
    check_ownership(holds)

    def check_snapshot():
        verify_snapshot(args.controller, options, before, holds, double_hop=single)

    check_snapshot()

    credentials = [
        controller(args.controller, "endpoint-credentials", e) for e in endpoints
    ]
    require(
        len({c["listen"] for c in credentials}) == len(labels),
        "Endpoints share a listener",
    )
    ports = [check_credentials(c) for c in credentials]

    check_timeout = min(args.timeout, 30)
    verify_egress(curl, credentials, ports, holds, check_timeout)
    print(f"  egress before the load matches all {len(labels)} reservation(s)")

    jobs = [
        (label, credential, port)
        for label, credential, port in zip(labels, credentials, ports)
        for _ in range(clients[label])
    ]
    rows = []

    print(
        f"Load: {args.rounds} round(s) of {len(jobs)} downloads of {args.bytes} bytes, "
        f"{'unlimited' if not args.rate_kib else f'{args.rate_kib} KiB/s each'}, at most {planned / MIB:g} MiB"
        f"{', HTTP/1.1 with Connection: close' if args.connection_close else ''}"
        f"{f', controlled origin, mode {mode}' if mode else ''}"
    )

    # validation_pass is written true only once every final check below has passed.
    def write_summary(validation_pass=False):
        summary = {
            "workload_kind": "single-double-hop" if single else "dual-profile",
            "layout": list(args.layout),
            "rounds": args.rounds,
            "planned_requests": sum(args.layout) * args.rounds,
            "completed_requests": len(rows),
            "validation_pass": validation_pass,
            "bytes": args.bytes,
            "rate_kib": args.rate_kib,
            "connection_close": args.connection_close,
            "budget_mib": args.budget_mib,
            "planned_bytes": planned,
            "controlled_mode": mode,
            "origin_cacert_sha256": cacert_sha256,
            **summarize(rows, args.layout, args.rounds),
        }

        if token:
            summary["expected_peer_tags"] = {
                label: peer_fingerprint(token, hold["ipv4"])
                for label, hold in zip(labels, holds)
            }
        (out / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")

        return summary

    with open(
        out / "requests.csv", "w", newline=""
    ) as f, concurrent.futures.ThreadPoolExecutor(max_workers=len(jobs)) as pool:
        writer = csv.DictWriter(f, fieldnames=FIELDS)
        writer.writeheader()

        try:
            for n in range(1, args.rounds + 1):
                barrier = threading.Barrier(len(jobs))
                futures = [
                    pool.submit(
                        fetch,
                        curl,
                        job,
                        n,
                        i + 1,
                        args.url,
                        args.bytes,
                        args.rate_kib,
                        args.timeout,
                        barrier,
                        args.connection_close,
                        token,
                        cacert,
                    )
                    for i, job in enumerate(jobs)
                ]

                try:
                    batch = [future.result() for future in futures]
                except threading.BrokenBarrierError:
                    raise SmokeFailure(
                        f"Round {n} could not start every download together"
                    )

                rows.extend(batch)
                write_rows(writer, batch)
                f.flush()

                counts = count_results(batch)
                print(
                    f"  round {n:3d}: "
                    + ", ".join(f"{k} {v}" for k, v in counts.items() if v)
                    + f"; peak in flight {peak_inflight(batch)}, established {peak_established(batch)}; "
                    f"slowest {max(row['ended_mono'] - row['started_mono'] for row in batch):.2f} s",
                    flush=True,
                )

                require(
                    counts["unexpected-transport"] == 0,
                    "A download did not go through its own endpoint",
                )
                check_snapshot()

                if n < args.rounds:
                    time.sleep(args.gap)

        finally:
            summary = write_summary()

    verify_egress(curl, credentials, ports, holds, check_timeout)
    print(f"  egress after the load matches all {len(labels)} reservation(s)")

    require(
        [controller(args.controller, "endpoint-credentials", e) for e in endpoints]
        == credentials,
        "Endpoint credentials changed",
    )
    check_snapshot()
    print("  reservations, ownership and credentials unchanged: yes")

    for label, entry in summary["profiles"].items():
        print(
            f"  {label}: {entry['requests']} requests, "
            + ", ".join(f"{k} {v}" for k, v in entry["results"].items())
            + f"; tls ready p50 {entry['tls_ready_s']['p50']} s, p95 {entry['tls_ready_s']['p95']} s; "
            f"total p50 {entry['total_s']['p50']} s, p95 {entry['total_s']['p95']} s"
        )

    print(
        f"  peak in flight {summary['peak_in_flight']}, peak established {summary['peak_established']}"
    )
    print(f"Results: {out}")

    total = len(rows)
    ok = summary["results"]["ok"]
    require(ok == total, f"{total - ok} of {total} downloads did not complete")
    require(
        total == summary["planned_requests"],
        f"{total} of {summary['planned_requests']} planned downloads ran",
    )
    write_summary(validation_pass=True)

    print(f"PASS: {total} downloads, layout {':'.join(map(str, args.layout))}")


if __name__ == "__main__":
    try:
        main()
    except SmokeFailure as e:
        print(f"FAIL: {e}", file=sys.stderr)
        sys.exit(1)
