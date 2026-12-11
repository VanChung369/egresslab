import json, sys
from pathlib import Path

HANDSHAKE = "failed to do websocket handshake"
NEW_PEER = "New UDP connection from"
REFUSED_CASES = ("untrusted_ca", "expired", "wrong_name", "no_trust_anchor", "no_secret", "wrong_secret",
                 "refused_destination", "mtls_no_cert", "mtls_wrong_ca", "dead_relay_closed", "dead_relay_silent")

out = {}
for run in sys.argv[1:]:
    logs = Path(run) / "logs"
    row = {}
    for case in REFUSED_CASES:
        text = (logs / f"{case}-client.log").read_text(errors="replace")
        row[case] = {"new_udp_connections": text.count(NEW_PEER), "handshake_errors": text.count(HANDSHAKE),
                     "log_bytes": len(text.encode())}
    out[Path(run).name] = row
print(json.dumps(out, indent=1))
