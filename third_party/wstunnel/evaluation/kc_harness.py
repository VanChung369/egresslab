#!/usr/bin/env python3
import json
import os
import secrets
import signal
import socket
import statistics
import subprocess
import sys
import threading
import time
from pathlib import Path

BIN = Path(sys.argv[1])
RUN = Path(sys.argv[2])
MODE = sys.argv[3] if len(sys.argv) > 3 else "all"
LOOP = "127.0.0.1"
RELAY = "relay.test"
OTHER = "other.test"
SERVER_PORT = 8443
DEAD_PORT = 8444
SILENT_PORT = 8445
LOCAL_PORT = 41820
ALLOWED = 51820
REFUSED = 51821
NEG_WAIT = 8.0
POS_WAIT = 8.0
SECRET = secrets.token_hex(16)
BASE_ENV = {"PATH": "/usr/bin:/bin", "HOME": str(RUN), "LANG": "C.UTF-8"}
PKI = RUN / "pki"
LOGS = RUN / "logs"
CLK = os.sysconf("SC_CLK_TCK")


def openssl(*args):
    subprocess.run(["openssl", *args], check=True, cwd=PKI, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)


def make_ca(name):
    openssl("req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes",
            "-keyout", f"{name}.key", "-out", f"{name}.pem", "-days", "3", "-subj", f"/CN=kc test {name}",
            "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "keyUsage=critical,keyCertSign,cRLSign")


def make_leaf(name, ca, cn, client=False, expired=False):
    openssl("req", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes",
            "-keyout", f"{name}.key", "-out", f"{name}.csr", "-subj", f"/CN={cn}")
    ext = PKI / f"{name}.ext"
    lines = ["basicConstraints=CA:FALSE", "keyUsage=critical,digitalSignature",
             f"extendedKeyUsage={'clientAuth' if client else 'serverAuth'}"]
    if not client:
        lines.append(f"subjectAltName=DNS:{cn}")
    ext.write_text("\n".join(lines) + "\n")
    if not expired:
        openssl("x509", "-req", "-in", f"{name}.csr", "-CA", f"{ca}.pem", "-CAkey", f"{ca}.key",
                "-CAcreateserial", "-out", f"{name}.pem", "-days", "2", "-extfile", ext.name)
        return
    (PKI / "newcerts").mkdir(exist_ok=True)
    (PKI / "index.txt").write_text("")
    (PKI / "serial").write_text("1000\n")
    (PKI / "ca.cnf").write_text(
        "[ca]\ndefault_ca=kc\n[kc]\ndir=.\ndatabase=index.txt\nnew_certs_dir=newcerts\nserial=serial\n"
        "default_md=sha256\npolicy=anything\nunique_subject=no\n[anything]\ncommonName=supplied\n")
    openssl("ca", "-batch", "-notext", "-config", "ca.cnf", "-cert", f"{ca}.pem", "-keyfile", f"{ca}.key",
            "-in", f"{name}.csr", "-out", f"{name}.pem", "-startdate", "20250101000000Z",
            "-enddate", "20250102000000Z", "-extfile", ext.name)


def build_pki():
    PKI.mkdir(parents=True)
    for ca in ("ca1", "ca2", "ca3"):
        make_ca(ca)
    make_leaf("good", "ca1", RELAY)
    make_leaf("untrusted", "ca2", RELAY)
    make_leaf("expired", "ca1", RELAY, expired=True)
    make_leaf("wrongname", "ca1", OTHER)
    make_leaf("client3", "ca3", "egresslab-client", client=True)
    make_leaf("client2", "ca2", "egresslab-client", client=True)
    for f in PKI.glob("*.key"):
        f.chmod(0o600)


class Echo(threading.Thread):
    def __init__(self, port):
        super().__init__(daemon=True)
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.sock.bind((LOOP, port))
        self.sock.settimeout(0.2)
        self.count = 0
        self.stopped = False

    def run(self):
        while not self.stopped:
            try:
                data, peer = self.sock.recvfrom(65535)
            except socket.timeout:
                continue
            self.count += 1
            self.sock.sendto(data, peer)


class Silent(threading.Thread):
    def __init__(self, port):
        super().__init__(daemon=True)
        self.sock = socket.socket()
        self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.sock.bind((LOOP, port))
        self.sock.listen(16)
        self.sock.settimeout(0.2)
        self.held = []
        self.stopped = False

    def run(self):
        while not self.stopped:
            try:
                conn, _ = self.sock.accept()
            except socket.timeout:
                continue
            self.held.append(conn)


def bound(proto, port):
    suffix = f":{port:04X}"
    with open(f"/proc/net/{proto}") as fh:
        next(fh)
        for line in fh:
            parts = line.split()
            if parts[1].endswith(suffix) and (proto == "udp" or parts[3] == "0A"):
                return True
    return False


def wait_bound(proto, port, timeout=10.0):
    t0 = time.monotonic()
    while time.monotonic() - t0 < timeout:
        if bound(proto, port):
            return round(time.monotonic() - t0, 3)
        time.sleep(0.005)
    return None


class Proc:
    def __init__(self, name, args, env):
        self.name = name
        full = dict(BASE_ENV)
        full.update(env)
        self.log = LOGS / f"{name}.log"
        self.fh = open(self.log, "ab")
        self.started = time.monotonic()
        self.p = subprocess.Popen([str(BIN), *args], env=full, stdin=subprocess.DEVNULL, stdout=self.fh,
                                  stderr=subprocess.STDOUT, start_new_session=True)

    def stats(self):
        pid = self.p.pid
        try:
            status = Path(f"/proc/{pid}/status").read_text()
            stat = Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()
            fds = len(os.listdir(f"/proc/{pid}/fd"))
        except (FileNotFoundError, ProcessLookupError):
            return None
        field = {l.split(":")[0]: l.split(":")[1].strip() for l in status.splitlines() if ":" in l}
        return {"rss_kib": int(field["VmRSS"].split()[0]), "hwm_kib": int(field["VmHWM"].split()[0]),
                "threads": int(field["Threads"]), "fds": fds,
                "cpu_s": round((int(stat[11]) + int(stat[12])) / CLK, 3)}

    def stop(self, timeout=5.0):
        if self.p.poll() is not None:
            self.fh.close()
            return {"exited_before_stop": self.p.returncode}
        t0 = time.monotonic()
        os.kill(self.p.pid, signal.SIGTERM)
        try:
            rc = self.p.wait(timeout)
            out = {"term_s": round(time.monotonic() - t0, 3), "rc": rc}
        except subprocess.TimeoutExpired:
            os.kill(self.p.pid, signal.SIGKILL)
            self.p.wait(5)
            out = {"term_s": None, "killed": True}
        self.fh.close()
        return out


def probe(port, timeout, payload=None):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.bind((LOOP, 0))
    s.settimeout(0.1)
    payload = payload if payload is not None else os.urandom(64)
    t0 = time.monotonic()
    last = None
    try:
        while time.monotonic() - t0 < timeout:
            if last is None or time.monotonic() - last >= 0.5:
                s.sendto(payload, (LOOP, port))
                last = time.monotonic()
            try:
                data, _ = s.recvfrom(65535)
            except socket.timeout:
                continue
            if data == payload:
                return round(time.monotonic() - t0, 3)
    finally:
        s.close()
    return None


def server_args(cert="good", mtls=None):
    args = ["server", f"wss://{LOOP}:{SERVER_PORT}", "--tls-certificate", str(PKI / f"{cert}.pem"),
            "--tls-private-key", str(PKI / f"{cert}.key"), "--restrict-to", f"{LOOP}:{ALLOWED}", "--log-lvl", "INFO"]
    if mtls:
        args += ["--tls-client-ca-certs", str(PKI / f"{mtls}.pem")]
    return args


def client_args(dest=ALLOWED, verify=True, port=SERVER_PORT, cert=None):
    args = ["client", "-L", f"udp://{LOOP}:{LOCAL_PORT}:{LOOP}:{dest}?timeout_sec=0", "--log-lvl", "INFO"]
    if verify:
        args.append("--tls-verify-certificate")
    if cert:
        args += ["--tls-certificate", str(PKI / f"{cert}.pem"), "--tls-private-key", str(PKI / f"{cert}.key")]
    return args + [f"wss://{RELAY}:{port}"]


SERVER_SECRET = {"WSTUNNEL_RESTRICT_HTTP_UPGRADE_PATH_PREFIX": SECRET}
CLIENT_OK = {"SSL_CERT_FILE": str(PKI / "ca1.pem"), "WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX": SECRET}


def without(env, key):
    return {k: v for k, v in env.items() if k != key}


def run_case(name, expect, server=None, client=None, wait=None, observe=0.0):
    sv = None
    out = {"expect": expect}
    if server is not None:
        sv = Proc(f"{name}-server", *server)
        out["server_bound_s"] = wait_bound("tcp", SERVER_PORT)
    cl = Proc(f"{name}-client", *client)
    out["client_bound_s"] = wait_bound("udp", LOCAL_PORT)
    before = {p: e.count for p, e in ECHO.items()}
    t0 = time.monotonic()
    out["echo_s"] = probe(LOCAL_PORT, wait or (POS_WAIT if expect == "pass" else NEG_WAIT))
    if observe:
        while time.monotonic() - t0 < observe:
            time.sleep(0.1)
    out["echo_counts"] = {p: e.count - before[p] for p, e in ECHO.items()}
    out["client_alive"] = cl.p.poll() is None
    out["client_stop"] = cl.stop()
    if sv:
        out["server_alive"] = sv.p.poll() is None
        out["server_stop"] = sv.stop()
    out["ports_free"] = not bound("tcp", SERVER_PORT) and not bound("udp", LOCAL_PORT)
    out["result"] = "pass" if out["echo_s"] is not None else "refused"
    out["as_expected"] = out["result"] == expect
    out["client_log_lines"] = tail(cl.log)
    if sv:
        out["server_log_lines"] = tail(sv.log)
    return out


def tail(path, n=6):
    lines = path.read_text(errors="replace").splitlines()
    return [l[-220:] for l in lines[-n:]]


def first_line_after(path, words):
    for line in path.read_text(errors="replace").splitlines():
        if any(w in line for w in words):
            return line[-220:]
    return None


def cases():
    good = (server_args(), SERVER_SECRET)
    ok = (client_args(), CLIENT_OK)
    res = {}
    res["control_first"] = run_case("control_first", "pass", good, ok)
    res["untrusted_ca"] = run_case("untrusted_ca", "refused", (server_args("untrusted"), SERVER_SECRET), ok)
    res["untrusted_ca_default_off"] = run_case("untrusted_ca_default_off", "pass",
                                               (server_args("untrusted"), SERVER_SECRET), (client_args(verify=False), CLIENT_OK))
    res["expired"] = run_case("expired", "refused", (server_args("expired"), SERVER_SECRET), ok)
    res["wrong_name"] = run_case("wrong_name", "refused", (server_args("wrongname"), SERVER_SECRET), ok)
    res["no_trust_anchor"] = run_case("no_trust_anchor", "refused", good, (client_args(), without(CLIENT_OK, "SSL_CERT_FILE")))
    res["no_secret"] = run_case("no_secret", "refused", good,
                                (client_args(), without(CLIENT_OK, "WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX")))
    res["wrong_secret"] = run_case("wrong_secret", "refused", good,
                                   (client_args(), dict(CLIENT_OK, WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX=secrets.token_hex(16))))
    res["refused_destination"] = run_case("refused_destination", "refused", good, (client_args(dest=REFUSED), CLIENT_OK))
    mtls_env = without(CLIENT_OK, "WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX")
    res["mtls_ok"] = run_case("mtls_ok", "pass", (server_args(mtls="ca3"), {}), (client_args(cert="client3"), mtls_env))
    res["mtls_no_cert"] = run_case("mtls_no_cert", "refused", (server_args(mtls="ca3"), {}), (client_args(), mtls_env))
    res["mtls_wrong_ca"] = run_case("mtls_wrong_ca", "refused", (server_args(mtls="ca3"), {}),
                                    (client_args(cert="client2"), mtls_env))
    res["dead_relay_closed"] = run_case("dead_relay_closed", "refused", None, (client_args(port=DEAD_PORT), CLIENT_OK),
                                        observe=12.0)
    res["dead_relay_closed"]["first_error"] = first_line_after(LOGS / "dead_relay_closed-client.log",
                                                               ("ERROR", "WARN", "rror", "refused"))
    silent = Silent(SILENT_PORT)
    silent.start()
    res["dead_relay_silent"] = run_case("dead_relay_silent", "refused", None, (client_args(port=SILENT_PORT), CLIENT_OK),
                                        observe=25.0)
    silent.stopped = True
    res["dead_relay_silent"]["connections_held"] = len(silent.held)
    res["dead_relay_silent"]["first_error"] = first_line_after(LOGS / "dead_relay_silent-client.log",
                                                               ("Timed out", "timed out", "WARN", "ERROR"))
    res["control_last"] = run_case("control_last", "pass", good, ok)
    return res


def rtt_series(port, sizes, timeout=3.0):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.bind((LOOP, 0))
    s.settimeout(timeout)
    rtts, bad, lost = [], 0, 0
    for size in sizes:
        payload = os.urandom(size)
        t0 = time.perf_counter()
        s.sendto(payload, (LOOP, port))
        try:
            data, _ = s.recvfrom(65535)
        except socket.timeout:
            lost += 1
            continue
        rtts.append((time.perf_counter() - t0) * 1000)
        if data != payload:
            bad += 1
    s.close()
    return rtts, bad, lost


def pct(values, q):
    if not values:
        return None
    values = sorted(values)
    return round(values[min(len(values) - 1, int(q * len(values)))], 3)


def measurements():
    out = {}
    sv = Proc("measure-server", *(server_args(), dict(SERVER_SECRET, SSLKEYLOGFILE=str(RUN / "server-keylog.txt"))))
    out["server_start_s"] = wait_bound("tcp", SERVER_PORT)
    cl = Proc("measure-client", *(client_args(), dict(CLIENT_OK, SSLKEYLOGFILE=str(RUN / "client-keylog.txt"))))
    out["client_start_s"] = wait_bound("udp", LOCAL_PORT)
    time.sleep(1.0)
    out["idle_before_traffic"] = {"client": cl.stats(), "server": sv.stats()}
    out["first_echo_s"] = probe(LOCAL_PORT, POS_WAIT)
    out["after_first_echo"] = {"client": cl.stats(), "server": sv.stats()}
    out["argv_has_secret"] = {n: SECRET.encode() in Path(f"/proc/{p.p.pid}/cmdline").read_bytes()
                              for n, p in (("client", cl), ("server", sv))}

    sizes = [1, 64, 512, 1024, 1280, 1400, 1472, 1500, 2048, 4096, 8192, 16384, 32768, 65000, 65507]
    per_size = {}
    for size in sizes:
        rtts, bad, lost = rtt_series(LOCAL_PORT, [size] * 20)
        per_size[size] = {"ok": len(rtts) - bad, "corrupt": bad, "lost": lost}
    out["datagram_sizes_20_each"] = per_size

    rng = [int.from_bytes(os.urandom(2), "big") % 1500 + 1 for _ in range(2000)]
    rtts, bad, lost = rtt_series(LOCAL_PORT, rng)
    out["random_2000"] = {"ok": len(rtts) - bad, "corrupt": bad, "lost": lost,
                          "rtt_ms_p50": pct(rtts, 0.5), "rtt_ms_p95": pct(rtts, 0.95), "rtt_ms_p99": pct(rtts, 0.99)}
    d_rtts, d_bad, d_lost = rtt_series(ALLOWED, rng)
    out["direct_2000"] = {"ok": len(d_rtts) - d_bad, "corrupt": d_bad, "lost": d_lost,
                          "rtt_ms_p50": pct(d_rtts, 0.5), "rtt_ms_p95": pct(d_rtts, 0.95), "rtt_ms_p99": pct(d_rtts, 0.99)}
    out["after_integrity"] = {"client": cl.stats(), "server": sv.stats()}

    burst = 5000
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.bind((LOOP, 0))
    s.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 8 << 20)
    s.settimeout(0.2)
    received = [0]
    peak = {"client": 0, "server": 0}
    done = threading.Event()

    def reader():
        quiet = time.monotonic()
        while time.monotonic() - quiet < 3.0:
            try:
                s.recvfrom(65535)
                received[0] += 1
                quiet = time.monotonic()
            except socket.timeout:
                pass
        done.set()

    def sampler():
        while not done.is_set():
            for n, p in (("client", cl), ("server", sv)):
                st = p.stats()
                if st:
                    peak[n] = max(peak[n], st["rss_kib"])
            time.sleep(0.02)

    cpu0 = {"client": cl.stats()["cpu_s"], "server": sv.stats()["cpu_s"]}
    threads = [threading.Thread(target=reader), threading.Thread(target=sampler)]
    for t in threads:
        t.start()
    payload = os.urandom(1400)
    t0 = time.perf_counter()
    for _ in range(burst):
        s.sendto(payload, (LOOP, LOCAL_PORT))
    send_s = time.perf_counter() - t0
    done.wait(60)
    for t in threads:
        t.join(5)
    s.close()
    after = {"client": cl.stats(), "server": sv.stats()}
    out["burst_1400B"] = {"sent": burst, "echoed": received[0], "send_s": round(send_s, 3),
                          "peak_rss_kib": peak, "cpu_s_used": {n: round(after[n]["cpu_s"] - cpu0[n], 3) for n in cpu0},
                          "after": after}
    time.sleep(3.0)
    out["settled_3s_after_burst"] = {"client": cl.stats(), "server": sv.stats()}
    out["client_stop"] = cl.stop()
    out["server_stop"] = sv.stop()
    out["ports_free"] = not bound("tcp", SERVER_PORT) and not bound("udp", LOCAL_PORT)
    out["keylog_lines"] = {n: (len((RUN / f"{n}-keylog.txt").read_text().splitlines())
                              if (RUN / f"{n}-keylog.txt").exists() else 0) for n in ("client", "server")}
    out["keylog_labels"] = sorted({l.split()[0] for n in ("client", "server") if (RUN / f"{n}-keylog.txt").exists()
                                   for l in (RUN / f"{n}-keylog.txt").read_text().splitlines() if l.strip()})
    return out


def hold(seconds):
    sv = Proc("hold-server", *(server_args(), SERVER_SECRET))
    wait_bound("tcp", SERVER_PORT)
    cl = Proc("hold-client", *(client_args(), CLIENT_OK))
    wait_bound("udp", LOCAL_PORT)
    ok = probe(LOCAL_PORT, POS_WAIT)
    print(json.dumps({"hold_echo_s": ok, "server_pid": sv.p.pid, "client_pid": cl.p.pid}), flush=True)
    time.sleep(seconds)
    print(json.dumps({"client_stop": cl.stop(), "server_stop": sv.stop()}), flush=True)


def main():
    RUN.mkdir(parents=True)
    LOGS.mkdir()
    build_pki()
    global ECHO
    ECHO = {ALLOWED: Echo(ALLOWED), REFUSED: Echo(REFUSED)}
    for e in ECHO.values():
        e.start()
    if MODE == "hold":
        hold(float(sys.argv[4]))
        return
    report = {"secret_len": len(SECRET), "cases": cases(), "measurements": measurements()}
    logs = b"".join(p.read_bytes() for p in LOGS.glob("*.log"))
    report["secret_in_logs"] = logs.count(SECRET.encode())
    report["leftover_wstunnel"] = subprocess.run(["pgrep", "-u", str(os.getuid()), "-x", "wstunnel"],
                                                 capture_output=True, text=True).stdout.split()
    (RUN / "report.json").write_text(json.dumps(report, indent=1))
    summary = {n: (c["result"], c["as_expected"], c.get("echo_s")) for n, c in report["cases"].items()}
    print(json.dumps({"summary": summary, "secret_in_logs": report["secret_in_logs"],
                      "leftover": report["leftover_wstunnel"]}, indent=1))


if __name__ == "__main__":
    main()
