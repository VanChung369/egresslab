import base64, hashlib, json, os, re, secrets, socket, ssl, sys, threading, time, importlib.util
from pathlib import Path

spec = importlib.util.spec_from_file_location("h", str(Path(__file__).resolve().with_name("kc_harness.py")))
sys.argv = [sys.argv[0], sys.argv[1], sys.argv[2], "leak"]
h = importlib.util.module_from_spec(spec)
spec.loader.exec_module(h)

LEVELS = ("WARN", "INFO", "DEBUG", "TRACE")
PROXY_PORT = 8446
PROBE_WAIT = 4.0
AUTH_USER = "kcuser"
PROXY_USER = "kcproxy"
HEADER_NAME = "X-Kc-Token"
ACCEPTED = "Tunnel accepted due to matched restriction"
REJECTED = "Rejecting"
JWT_SHAPE = re.compile(rb"eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}")

WRONG_PREFIX = secrets.token_hex(16)
AUTH_PASS = secrets.token_hex(16)
WRONG_PASS = secrets.token_hex(16)
HEADER_SECRET = secrets.token_hex(16)
PROXY_PASS = secrets.token_hex(16)
JWT_MARK = secrets.token_hex(16)
CLAIM_MARK = secrets.token_hex(16)


def b64(text):
    return base64.b64encode(text.encode()).decode()


def b64url(text):
    return base64.urlsafe_b64encode(text.encode()).decode().rstrip("=")


CLAIMS_TOKEN = ".".join((b64url('{"alg":"HS256","typ":"JWT"}'),
                         b64url(f'{{"rp":"{CLAIM_MARK}","id":"x","p":"x","r":"x"}}'), "c2ln"))


SECRETS = {
    "path_prefix": h.SECRET,
    "wrong_path_prefix": WRONG_PREFIX,
    "auth_password": AUTH_PASS,
    "auth_basic": b64(f"{AUTH_USER}:{AUTH_PASS}"),
    "wrong_password": WRONG_PASS,
    "wrong_basic": b64(f"{AUTH_USER}:{WRONG_PASS}"),
    "header_value": HEADER_SECRET,
    "proxy_password": PROXY_PASS,
    "proxy_basic": b64(f"{PROXY_USER}:{PROXY_PASS}"),
    "raw_jwt_header": JWT_MARK,
    "claims_token": CLAIMS_TOKEN,
    "claim_value": CLAIM_MARK,
}


def at(args, level):
    args = list(args)
    args[args.index("--log-lvl") + 1] = level
    return args


def restriction_file():
    path = h.RUN / "restrictions.yaml"
    path.write_text(
        "restrictions:\n"
        "  - name: \"kc leak scan\"\n"
        "    match:\n"
        f"      - !PathPrefix \"^{h.SECRET}$\"\n"
        f"      - !Authorization \"^Basic {SECRETS['auth_basic']}$\"\n"
        "    allow:\n"
        "      - !Tunnel\n"
        "        protocol:\n"
        "          - Udp\n"
        "        port:\n"
        f"          - {h.ALLOWED}\n"
        "        host: ^.*$\n"
        "        cidr:\n"
        f"          - {h.LOOP}/32\n")
    return path


def file_server_args():
    args = h.server_args()
    i = args.index("--restrict-to")
    del args[i:i + 2]
    return args + ["--restrict-config", str(restriction_file())]


def http2_client_args():
    args = h.client_args()
    args[-1] = f"https://{h.RELAY}:{h.SERVER_PORT}"
    return args


def auth_client_args(password):
    return h.client_args() + ["--http-upgrade-credentials", f"{AUTH_USER}:{password}",
                              "-H", f"{HEADER_NAME}: {HEADER_SECRET}"]


class FakeProxy(threading.Thread):
    def __init__(self, port):
        super().__init__(daemon=True)
        self.sock = socket.socket()
        self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.sock.bind((h.LOOP, port))
        self.sock.listen(16)
        self.sock.settimeout(0.2)
        self.requests = 0
        self.stopped = False

    def run(self):
        while not self.stopped:
            try:
                conn, _ = self.sock.accept()
            except socket.timeout:
                continue
            with conn:
                conn.settimeout(2)
                try:
                    conn.recv(4096)
                    self.requests += 1
                    conn.sendall(b"HTTP/1.0 407 Proxy Authentication Required\r\n\r\n")
                except OSError:
                    pass


def raw_request(request):
    ctx = ssl.create_default_context(cafile=str(h.PKI / "ca1.pem"))
    with socket.create_connection((h.LOOP, h.SERVER_PORT), timeout=5) as raw:
        with ctx.wrap_socket(raw, server_hostname=h.RELAY) as s:
            s.sendall(request.encode())
            try:
                return s.recv(256).split(b"\r\n", 1)[0].decode(errors="replace")
            except OSError as err:
                return f"error {err.__class__.__name__}"


def upgrade(path, extra=""):
    key = base64.b64encode(os.urandom(16)).decode()
    return (f"GET {path} HTTP/1.1\r\nHost: {h.RELAY}:{h.SERVER_PORT}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
            f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n{extra}\r\n")


RAW = {
    "not_upgrade": f"GET /{h.SECRET}/events HTTP/1.1\r\nHost: {h.RELAY}\r\n\r\n",
    "bad_path": upgrade(f"/{h.SECRET}/elsewhere"),
    "bad_jwt": upgrade(f"/{h.SECRET}/events", f"Sec-WebSocket-Protocol: v1, authorization.bearer.{JWT_MARK}\r\n"),
    "bad_claims": upgrade(f"/{h.SECRET}/events", f"Sec-WebSocket-Protocol: v1, authorization.bearer.{CLAIMS_TOKEN}\r\n"),
}


def client_case(level, name, expect, server, client):
    sv = h.Proc(f"{level}-{name}-server", at(server[0], level), server[1])
    h.wait_bound("tcp", h.SERVER_PORT)
    cl = h.Proc(f"{level}-{name}-client", at(client[0], level), client[1])
    h.wait_bound("udp", h.LOCAL_PORT)
    echo = h.probe(h.LOCAL_PORT, PROBE_WAIT)
    cl.stop()
    sv.stop()
    result = "pass" if echo is not None else "refused"
    return {"expect": expect, "result": result, "as_expected": result == expect,
            "logs": {"client": cl.log.name, "server": sv.log.name}}


def raw_case(level):
    sv = h.Proc(f"{level}-raw-server", at(file_server_args(), level), {})
    h.wait_bound("tcp", h.SERVER_PORT)
    status = {name: raw_request(req) for name, req in RAW.items()}
    time.sleep(0.5)
    sv.stop()
    refused = all(" 400" in s for s in status.values())
    return {"expect": "refused", "status": status, "as_expected": refused, "logs": {"server": sv.log.name}}


def proxy_case(level):
    env = dict(h.CLIENT_OK, WSTUNNEL_HTTP_PROXY_LOGIN=PROXY_USER, WSTUNNEL_HTTP_PROXY_PASSWORD=PROXY_PASS)
    before = PROXY.requests
    cl = h.Proc(f"{level}-proxy-client", at(h.client_args() + ["--http-proxy", f"http://{h.LOOP}:{PROXY_PORT}"], level), env)
    h.wait_bound("udp", h.LOCAL_PORT)
    echo = h.probe(h.LOCAL_PORT, PROBE_WAIT)
    cl.stop()
    return {"expect": "refused", "result": "pass" if echo else "refused", "proxy_requests": PROXY.requests - before,
            "as_expected": echo is None and PROXY.requests > before, "logs": {"client": cl.log.name}}


def scan(path):
    data = path.read_bytes()
    return {"lines": data.count(b"\n"), "bytes": len(data),
            "hits": {k: data.count(v.encode()) for k, v in SECRETS.items() if data.count(v.encode())},
            "jwt_shaped": len(JWT_SHAPE.findall(data)),
            "accepted_events": data.count(ACCEPTED.encode()), "rejected_events": data.count(REJECTED.encode())}


def level_run(level):
    env_server = (h.server_args(), h.SERVER_SECRET)
    file_server = (file_server_args(), {})
    mtls_server = (h.server_args(mtls="ca3"), {})
    mtls_env = h.without(h.CLIENT_OK, "WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX")
    cases = {
        "valid_prefix": client_case(level, "valid_prefix", "pass", env_server, (h.client_args(), h.CLIENT_OK)),
        "wrong_prefix": client_case(level, "wrong_prefix", "refused", env_server,
                                    (h.client_args(), dict(h.CLIENT_OK, WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX=WRONG_PREFIX))),
        "missing_prefix": client_case(level, "missing_prefix", "refused", env_server,
                                      (h.client_args(), h.without(h.CLIENT_OK, "WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX"))),
        "valid_http2": client_case(level, "valid_http2", "pass", env_server, (http2_client_args(), h.CLIENT_OK)),
        "mtls_wrong_prefix": client_case(level, "mtls_wrong_prefix", "refused", mtls_server,
                                         (h.client_args(cert="client3"),
                                          dict(mtls_env, WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX=WRONG_PREFIX))),
        "valid_auth": client_case(level, "valid_auth", "pass", file_server, (auth_client_args(AUTH_PASS), h.CLIENT_OK)),
        "wrong_auth": client_case(level, "wrong_auth", "refused", file_server, (auth_client_args(WRONG_PASS), h.CLIENT_OK)),
        "missing_auth": client_case(level, "missing_auth", "refused", file_server, (h.client_args(), h.CLIENT_OK)),
        "raw": raw_case(level),
        "proxy": proxy_case(level),
    }
    logs = {p.name: scan(p) for p in sorted(h.LOGS.glob(f"{level}-*.log"))}
    leaks = {n: s["hits"] for n, s in logs.items() if s["hits"] or s["jwt_shaped"]}
    jwt = {n: s["jwt_shaped"] for n, s in logs.items() if s["jwt_shaped"]}
    empty = sorted(n for n, s in logs.items() if s["lines"] == 0)
    servers = {n: s for n, s in logs.items() if n.endswith("-server.log")}
    missing = []
    if level != "WARN":
        for name in ("valid_prefix", "valid_http2", "valid_auth"):
            if servers[f"{level}-{name}-server.log"]["accepted_events"] == 0:
                missing.append(f"{name}: accepted")
    for name in ("wrong_prefix", "missing_prefix", "mtls_wrong_prefix", "wrong_auth", "missing_auth", "raw"):
        if servers[f"{level}-{name}-server.log"]["rejected_events"] == 0:
            missing.append(f"{name}: rejected")
    wrong = sorted(n for n, c in cases.items() if not c["as_expected"])
    silent = sum(s["lines"] for s in logs.values()) == 0
    verdict = "LEAK" if leaks else "INCONCLUSIVE" if (silent or missing or wrong) else "PASS"
    return {"verdict": verdict, "leaks": leaks, "jwt_shaped": jwt, "empty_logs": empty, "missing_events": missing,
            "unexpected_results": wrong, "cases": cases, "logs": logs}


h.RUN.mkdir(parents=True)
h.LOGS.mkdir()
h.build_pki()
h.ECHO = {h.ALLOWED: h.Echo(h.ALLOWED), h.REFUSED: h.Echo(h.REFUSED)}
for e in h.ECHO.values():
    e.start()
PROXY = FakeProxy(PROXY_PORT)
PROXY.start()

report = {"binary_sha256": hashlib.sha256(h.BIN.read_bytes()).hexdigest(),
          "secret_lengths": {k: len(v) for k, v in SECRETS.items()},
          "levels": {level: level_run(level) for level in LEVELS}}
(h.RUN / "report.json").write_text(json.dumps(report, indent=1))
print(json.dumps({"binary_sha256": report["binary_sha256"],
                  "verdicts": {l: r["verdict"] for l, r in report["levels"].items()},
                  "leaks": {l: r["leaks"] for l, r in report["levels"].items()},
                  "missing_events": {l: r["missing_events"] for l, r in report["levels"].items()},
                  "unexpected_results": {l: r["unexpected_results"] for l, r in report["levels"].items()},
                  "lines": {l: sum(s["lines"] for s in r["logs"].values()) for l, r in report["levels"].items()}},
                 indent=1))
