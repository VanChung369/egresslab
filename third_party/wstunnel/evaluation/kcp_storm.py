import hashlib, json, socket, sys, time, importlib.util
from pathlib import Path

spec = importlib.util.spec_from_file_location("h", str(Path(__file__).resolve().with_name("kc_harness.py")))
sys.argv = [sys.argv[0], sys.argv[1], sys.argv[2], "storm"]
h = importlib.util.module_from_spec(spec)
spec.loader.exec_module(h)

WINDOW = 5
HANDSHAKE = "failed to do websocket handshake"
NEW_PEER = "New UDP connection from"
BURST = 10


def counts(proc):
    text = proc.log.read_text(errors="replace")
    return text.count(HANDSHAKE), text.count(NEW_PEER)


def observe(cl, sv, windows, each=None):
    out = []
    e0, n0 = counts(cl)
    c0, s0 = cl.stats()["cpu_s"], sv.stats()["cpu_s"]
    for i in range(windows):
        if each:
            each(i)
        time.sleep(WINDOW)
        e1, n1 = counts(cl)
        c1, s1 = cl.stats()["cpu_s"], sv.stats()["cpu_s"]
        out.append({"t": WINDOW * (i + 1), "handshake_errors": e1 - e0, "new_udp_connections": n1 - n0,
                    "client_cpu_pct": round((c1 - c0) / WINDOW * 100), "server_cpu_pct": round((s1 - s0) / WINDOW * 100),
                    "client_fds": cl.stats()["fds"], "client_rss_kib": cl.stats()["rss_kib"]})
        e0, n0, c0, s0 = e1, n1, c1, s1
    return out


def case(name, windows, send):
    sv = h.Proc(f"{name}-server", h.server_args(), h.SERVER_SECRET)
    h.wait_bound("tcp", h.SERVER_PORT)
    cl = h.Proc(f"{name}-client", h.client_args(dest=h.REFUSED), h.CLIENT_OK)
    h.wait_bound("udp", h.LOCAL_PORT)
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.bind((h.LOOP, 0))
    try:
        result = {"windows": observe(cl, sv, windows, lambda i: send(s, i))}
    finally:
        s.close()
    result["totals"] = dict(zip(("handshake_errors", "new_udp_connections"), counts(cl)))
    result["echo_refused_port"] = h.ECHO[h.REFUSED].count
    result["client_stop"] = cl.stop()
    result["server_stop"] = sv.stop()
    result["log_bytes"] = {"client": cl.log.stat().st_size, "server": sv.log.stat().st_size}
    return result


def one(s, i):
    if i == 0:
        s.sendto(b"one", (h.LOOP, h.LOCAL_PORT))


def burst(s, i):
    if i == 0:
        for n in range(BURST):
            s.sendto(b"burst%d" % n, (h.LOOP, h.LOCAL_PORT))


def periodic(s, i):
    s.sendto(b"tick%d" % i, (h.LOOP, h.LOCAL_PORT))


h.RUN.mkdir(parents=True)
h.LOGS.mkdir()
h.build_pki()
h.ECHO = {h.ALLOWED: h.Echo(h.ALLOWED), h.REFUSED: h.Echo(h.REFUSED)}
for e in h.ECHO.values():
    e.start()

out = {"binary_sha256": hashlib.sha256(h.BIN.read_bytes()).hexdigest(),
       "one_datagram": case("one", 6, one),
       "burst": case("burst", 3, burst) | {"datagrams": BURST},
       "periodic_every_5s": case("periodic", 6, periodic)}
print(json.dumps(out, indent=1))
