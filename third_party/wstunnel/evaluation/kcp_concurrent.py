import hashlib, json, os, socket, sys, threading, time, importlib.util
from pathlib import Path

spec = importlib.util.spec_from_file_location("h", str(Path(__file__).resolve().with_name("kc_harness.py")))
sys.argv = [sys.argv[0], sys.argv[1], sys.argv[2], "concurrent"]
h = importlib.util.module_from_spec(spec)
spec.loader.exec_module(h)

HANDSHAKE = "failed to do websocket handshake"
REFUSED_LOCAL_PORT = 41821
ALLOWED_PEERS = 5
REFUSED_PEERS = 50
ROUNDS = 3
ECHO_WAIT = 8.0
SETTLE = 3.0


def handshakes(proc):
    return proc.log.read_text(errors="replace").count(HANDSHAKE)


def peer_socket():
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.bind((h.LOOP, 0))
    s.settimeout(0.1)
    return s


def echo_round(sockets, tag):
    results = [None] * len(sockets)

    def run(i, s):
        payload = f"{tag}-{i}-".encode() + os.urandom(16)
        t0 = time.monotonic()
        last = None
        while time.monotonic() - t0 < ECHO_WAIT:
            if last is None or time.monotonic() - last >= 0.5:
                s.sendto(payload, (h.LOOP, h.LOCAL_PORT))
                last = time.monotonic()
            try:
                data, _ = s.recvfrom(65535)
            except socket.timeout:
                continue
            if data == payload:
                results[i] = round(time.monotonic() - t0, 3)
                return

    threads = [threading.Thread(target=run, args=(i, s)) for i, s in enumerate(sockets)]
    for t in threads:
        t.start()
    return threads, results


def refused_burst():
    for i in range(REFUSED_PEERS):
        s = peer_socket()
        s.sendto(b"refused-%d" % i, (h.LOOP, REFUSED_LOCAL_PORT))
        s.close()
        time.sleep(0.05)


def main():
    h.RUN.mkdir(parents=True)
    h.LOGS.mkdir()
    h.build_pki()
    h.ECHO = {h.ALLOWED: h.Echo(h.ALLOWED), h.REFUSED: h.Echo(h.REFUSED)}
    for e in h.ECHO.values():
        e.start()

    sv = h.Proc("concurrent-server", h.server_args(), h.SERVER_SECRET)
    h.wait_bound("tcp", h.SERVER_PORT)
    args = h.client_args()
    args[-1:-1] = ["-L", f"udp://{h.LOOP}:{REFUSED_LOCAL_PORT}:{h.LOOP}:{h.REFUSED}?timeout_sec=0"]
    cl = h.Proc("concurrent-client", args, h.CLIENT_OK)
    h.wait_bound("udp", h.LOCAL_PORT)
    h.wait_bound("udp", REFUSED_LOCAL_PORT)
    idle = cl.stats()

    peers = [peer_socket() for _ in range(ALLOWED_PEERS)]
    threads, warmup = echo_round(peers, "warmup")
    for t in threads:
        t.join()
    time.sleep(SETTLE)
    warm = cl.stats()
    hs_before = handshakes(cl)

    rounds = []
    for r in range(ROUNDS):
        threads, echoes = echo_round(peers, f"round{r}")
        refused_burst()
        for t in threads:
            t.join()
        rounds.append(echoes)
    time.sleep(SETTLE)
    after = cl.stats()
    hs = handshakes(cl) - hs_before

    for s in peers:
        s.close()
    out = {
        "binary_sha256": hashlib.sha256(h.BIN.read_bytes()).hexdigest(),
        "allowed_peers": ALLOWED_PEERS, "refused_peers_per_round": REFUSED_PEERS, "rounds": ROUNDS,
        "warmup_echo_s": warmup, "round_echo_s": rounds,
        "allowed_all_echoed": all(x is not None for x in warmup) and all(x is not None for r in rounds for x in r),
        "refused_handshake_errors": hs, "refused_datagrams": REFUSED_PEERS * ROUNDS,
        "echo_refused_port": h.ECHO[h.REFUSED].count,
        "client_stats": {"idle": idle, "warm": warm, "after": after},
        "fd_delta_after_refused": after["fds"] - warm["fds"],
        "client_stop": cl.stop(), "server_stop": sv.stop(),
        "log_bytes": {"client": cl.log.stat().st_size, "server": sv.log.stat().st_size},
    }
    out["as_expected"] = (out["allowed_all_echoed"] and out["refused_handshake_errors"] <= out["refused_datagrams"]
                          and out["echo_refused_port"] == 0 and out["fd_delta_after_refused"] <= 0)
    print(json.dumps(out, indent=1))


main()
