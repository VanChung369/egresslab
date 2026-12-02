import runpy
import socket
import unittest
from pathlib import Path

syn = runpy.run_path(str(Path(__file__).with_name("syn-count.py")))

TOKEN = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
LAB, ORIGIN = socket.inet_aton("10.2.0.2"), socket.inet_aton("203.0.113.7")
OUT, HOST = syn["PACKET_OUTGOING"], 0


def segment(src, dst, sport, dport, flags, frag=0, ihl=5):
    header = bytearray(ihl * 4)
    header[0] = 0x40 | ihl
    header[6:8] = frag.to_bytes(2, "big")
    header[9] = 6
    header[12:16], header[16:20] = src, dst
    tcp = bytearray(20)
    tcp[0:2], tcp[2:4], tcp[13] = sport.to_bytes(2, "big"), dport.to_bytes(2, "big"), flags
    return bytes(header + tcp)


class ParseTest(unittest.TestCase):
    def test_parse(self):
        self.assertEqual(syn["parse"](segment(LAB, ORIGIN, 40000, 11451, 0x02)), (LAB, ORIGIN, 40000, 11451, 0x02))
        self.assertEqual(syn["parse"](segment(LAB, ORIGIN, 40000, 11451, 0x12, ihl=6))[2:], (40000, 11451, 0x12))

    def test_parse_refuses(self):
        good = segment(LAB, ORIGIN, 40000, 11451, 0x02)
        udp = bytearray(good)
        udp[9] = 17
        for name, data in {"short": good[:30], "udp": bytes(udp), "fragment": segment(LAB, ORIGIN, 1, 2, 2, frag=8),
                           "ipv6": b"\x60" + good[1:], "bad ihl": b"\x44" + good[1:]}.items():
            with self.subTest(name):
                self.assertIsNone(syn["parse"](data))

    def test_filter_jumps_stay_inside(self):
        program = syn["SYN_FILTER"]
        for i, (code, jt, jf, _) in enumerate(program):
            if code & 0x07 == 0x05:
                self.assertLess(i + 1 + max(jt, jf), len(program))
        self.assertEqual(program[-2:], ((0x06, 0, 0, 0xFFFF), (0x06, 0, 0, 0)))

    def test_peer_tag_matches_the_origin(self):
        # The vector in controlled-origin/main_test.go and test_dual_tunnel_load.py.
        self.assertEqual(syn["peer_tag"](TOKEN, ORIGIN), "b3378fbbbc358caa9763f534a333c7a579f7d2f9b5fb03e8c6593308b16c6d5c")


class AccountTest(unittest.TestCase):
    def feed(self, mode, packets, token=None):
        c = syn["Connections"]()
        for pkttype, data, now in packets:
            syn["account"](c, mode, "A", pkttype, syn["parse"](data), 11451, now, token)
        return list(c.records())

    def test_lab(self):
        records = self.feed("lab", [
            (OUT, segment(LAB, ORIGIN, 40000, 11451, 0x02), 100.0),
            (OUT, segment(LAB, ORIGIN, 40000, 11451, 0x02), 101.0),
            (HOST, segment(ORIGIN, LAB, 11451, 40000, 0x12), 101.3),
            (HOST, segment(LAB, ORIGIN, 40000, 11451, 0x02), 101.0),   # a loopback copy, not sent
            (OUT, segment(LAB, ORIGIN, 40001, 443, 0x02), 102.0),      # another port
            (OUT, segment(ORIGIN, LAB, 11451, 40002, 0x12), 102.0),    # a SYN-ACK sent, not got
            (OUT, segment(LAB, ORIGIN, 40003, 11451, 0x02), 103.0),
        ])
        self.assertEqual(records, [{"label": "A", "first": 100.0, "syns_ms": [0, 1000], "synacks_ms": [1300]},
                                   {"label": "A", "first": 103.0, "syns_ms": [0], "synacks_ms": []}])

    def test_port_reused_later_is_a_new_connection(self):
        records = self.feed("lab", [(OUT, segment(LAB, ORIGIN, 40000, 11451, 0x02), 100.0),
                                    (OUT, segment(LAB, ORIGIN, 40000, 11451, 0x02), 120.0)])
        self.assertEqual([r["first"] for r in records], [100.0, 120.0])

    def test_origin(self):
        records = self.feed("origin", [
            (HOST, segment(ORIGIN, LAB, 50000, 11451, 0x02), 100.0),
            (OUT, segment(LAB, ORIGIN, 11451, 50000, 0x12), 100.001),
            (HOST, segment(ORIGIN, LAB, 50000, 11451, 0x10), 100.2),    # the ACK: no SYN, ignored
            (OUT, segment(ORIGIN, LAB, 50001, 11451, 0x02), 101.0),     # sent, not got
        ], TOKEN)
        self.assertEqual(records, [{"label": syn["peer_tag"](TOKEN, ORIGIN), "first": 100.0, "syns_ms": [0],
                                    "synacks_ms": [1]}])
        self.assertNotIn("203.0.113.7", str(records))

    def test_usage(self):
        self.assertEqual(syn["main"](["syn-count.py", "lab", "out"]), 2)
        self.assertEqual(syn["main"](["syn-count.py", "lab", "out", "x", "A=ns"]), 2)
        self.assertEqual(syn["main"](["syn-count.py", "lab", "out", "11451", "A=../x"]), 2)


if __name__ == "__main__":
    unittest.main()
