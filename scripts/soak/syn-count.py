#!/usr/bin/env python3
"""Count TCP SYNs and SYN-ACKs per connection, at the lab and at the origin (Step 46D.6D), as root.

usage: syn-count.py lab OUT PORT LABEL=NAMESPACE...
       syn-count.py origin OUT PORT TOKEN_FILE

lab: one packet socket per lab namespace, opened inside it; the process returns to its own namespace
at once, so no process stays in a lab (the helper's monitor faults a lab that holds one). It records
each connection to PORT, keyed by its local port: the SYNs it sent and the SYN-ACKs it got.
origin: on the origin's host, each connection from a peer to PORT: the SYNs it got and the SYN-ACKs
it sent, under the peer's tag (the controlled origin's HMAC of the address with the token), so
dual-tunnel-load.py's expected_peer_tags name the profile.

A kernel filter passes only TCP segments with SYN set. OUT gets a header line, then one JSON line per
connection when it stops: wall-clock times, never an address or a port. It stops on SIGTERM or after
SECONDS (2 hours); lab mode also as soon as a namespace is gone. Its sockets hold their namespaces, so
it must stop before the labs are deleted (wsl-root.sh syncount-stop).
"""

import ctypes
import hashlib
import hmac
import ipaddress
import json
import os
import select
import signal
import socket
import struct
import sys
import time

CLONE_NEWNET = 0x40000000
ETH_P_ALL = 0x0003
SO_ATTACH_FILTER = 26
PACKET_OUTGOING = 4
SECONDS = 7200
REUSE_AFTER = 10.0  # a SYN this long after a key's last one starts a new connection

# IPv4, TCP, not a later fragment, SYN set: (code, jt, jf, k).
SYN_FILTER = (
    (0x30, 0, 0, 9),        # ldb [9]
    (0x15, 0, 6, 6),        # jeq #6, else drop
    (0x28, 0, 0, 6),        # ldh [6]
    (0x45, 4, 0, 0x1FFF),   # jset #0x1fff: a fragment, drop
    (0xB1, 0, 0, 0),        # ldxb 4*([0]&0xf)
    (0x50, 0, 0, 13),       # ldb [x+13]
    (0x45, 0, 1, 0x02),     # jset #SYN, else drop
    (0x06, 0, 0, 0xFFFF),   # accept
    (0x06, 0, 0, 0),        # drop
)


def parse(data):
    """(source, destination, source port, destination port, flags) of an IPv4 TCP segment, or None."""
    if len(data) < 20 or data[0] >> 4 != 4 or data[9] != 6 or int.from_bytes(data[6:8], "big") & 0x1FFF:
        return None

    ihl = (data[0] & 0x0F) * 4
    if ihl < 20 or len(data) < ihl + 14:
        return None

    return (bytes(data[12:16]), bytes(data[16:20]), int.from_bytes(data[ihl:ihl + 2], "big"),
            int.from_bytes(data[ihl + 2:ihl + 4], "big"), data[ihl + 13])


def peer_tag(token, address):
    """The controlled origin's peer_tag for a 4-byte address (peerFingerprint in its main.go)."""
    message = ("egresslab-origin-peer-v1:" + str(ipaddress.IPv4Address(address))).encode()
    return hmac.new(token.encode(), message, hashlib.sha256).hexdigest()


class Connections:
    """Connections by key; a SYN long after a key's last one starts a new connection."""

    def __init__(self):
        self.open, self.done = {}, []

    def syn(self, key, label, now):
        c = self.open.get(key)
        if c is not None and now - c["syns"][-1] > REUSE_AFTER:
            self.done.append(self.open.pop(key))
            c = None
        if c is None:
            c = self.open[key] = {"label": label, "syns": [], "synacks": []}
        c["syns"].append(now)

    def synack(self, key, now):
        c = self.open.get(key)
        if c is not None:
            c["synacks"].append(now)

    def records(self):
        for c in self.done + list(self.open.values()):
            first = c["syns"][0]
            yield {"label": c["label"], "first": round(first, 3),
                   "syns_ms": [round((t - first) * 1000) for t in c["syns"]],
                   "synacks_ms": [round((t - first) * 1000) for t in c["synacks"]]}


def account(connections, mode, label, pkttype, segment, port, now, token=None):
    """Records one segment; lab keys by local port, origin by peer address and port."""
    src, dst, sport, dport, flags = segment
    syn_only, syn_ack = flags & 0x12 == 0x02, flags & 0x12 == 0x12
    outgoing = pkttype == PACKET_OUTGOING

    if mode == "lab":
        if outgoing and syn_only and dport == port:
            connections.syn((label, sport), label, now)
        elif not outgoing and syn_ack and sport == port:
            connections.synack((label, dport), now)
    elif not outgoing and syn_only and dport == port:
        connections.syn((src, sport), peer_tag(token, src), now)
    elif outgoing and syn_ack and sport == port:
        connections.synack((dst, dport), now)


libc = ctypes.CDLL("libc.so.6", use_errno=True) if sys.platform == "linux" else None


def setns(fd):
    if libc.setns(fd, CLONE_NEWNET) != 0:
        err = ctypes.get_errno()
        raise OSError(err, os.strerror(err))


def packet_socket():
    sock = socket.socket(socket.AF_PACKET, socket.SOCK_DGRAM, socket.htons(ETH_P_ALL))
    program = ctypes.create_string_buffer(b"".join(struct.pack("HBBI", *i) for i in SYN_FILTER))
    sock.setsockopt(socket.SOL_SOCKET, SO_ATTACH_FILTER, struct.pack("HL", len(SYN_FILTER), ctypes.addressof(program)))
    return sock


def open_in(namespace):
    home = os.open("/proc/self/ns/net", os.O_RDONLY)
    lab = os.open("/run/netns/" + namespace, os.O_RDONLY)
    try:
        setns(lab)
        try:
            return packet_socket()
        finally:
            setns(home)
    finally:
        os.close(lab)
        os.close(home)


def main(argv):
    if len(argv) < 5 or argv[1] not in ("lab", "origin") or not argv[3].isdigit():
        print(__doc__.split("\n\n")[1], file=sys.stderr)
        return 2

    mode, out, port = argv[1], argv[2], int(argv[3])
    token, sockets, namespaces = None, {}, {}

    if mode == "lab":
        for pair in argv[4:]:
            label, sep, namespace = pair.partition("=")
            if not sep or not label or "/" in namespace or not namespace:
                print(f"bad LABEL=NAMESPACE: {pair}", file=sys.stderr)
                return 2
            namespaces[label] = namespace
        for label, namespace in namespaces.items():
            sockets[open_in(namespace)] = label
        home = os.stat("/proc/self/ns/net").st_ino
        if any(os.stat("/run/netns/" + ns).st_ino == home for ns in namespaces.values()):
            print("still inside a lab namespace", file=sys.stderr)
            return 1
    else:
        with open(argv[4], encoding="ascii") as f:
            token = f.read().strip()
        sockets[packet_socket()] = "origin"

    stop = []
    signal.signal(signal.SIGTERM, lambda *_: stop.append("SIGTERM"))
    signal.signal(signal.SIGINT, lambda *_: stop.append("SIGINT"))
    started, connections = time.time(), Connections()
    print("ready " + " ".join(sorted(set(sockets.values()))), flush=True)

    while not stop:
        if time.time() - started > SECONDS:
            stop.append("time")
        gone = [label for label, ns in namespaces.items() if not os.path.exists("/run/netns/" + ns)]
        if gone:
            stop.append("namespace gone: " + ",".join(gone))
        try:
            ready, _, _ = select.select(list(sockets), [], [], 1.0)
        except InterruptedError:
            continue
        for sock in ready:
            data, address = sock.recvfrom(65535)
            segment = parse(data)
            if segment is not None:
                account(connections, mode, sockets[sock], address[2], segment, port, time.time(), token)

    for sock in sockets:
        sock.close()

    with open(out, "w", encoding="utf-8") as f:
        f.write(json.dumps({"mode": mode, "port": port, "labels": sorted(set(sockets.values())) if mode == "lab" else [],
                            "started": round(started, 3), "stopped": round(time.time(), 3), "reason": stop[0]}) + "\n")
        for record in connections.records():
            f.write(json.dumps(record) + "\n")

    print(f"stopped ({stop[0]})", flush=True)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
