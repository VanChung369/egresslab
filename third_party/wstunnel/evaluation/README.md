# wstunnel retry-storm evaluation

These files are kept here so that every machine has the same copy. Nothing in them is pinned; since 2026-12-11 the manifest pins the fork's `11.1.0-egresslab.1`. Since 2026-12-11 the owner evaluates a fork, `VanChung369/wstunnel`, instead of waiting for an upstream release. Its `main` (`f655967`) holds `udp-unread-drop.patch` (PR #1), the credential-logging fix (PR #2) and the release hardening (PR #3); its release `11.1.0-egresslab.1` is published and pinned, with the arm64 runtime run still open (`docs/TRANSPORT-EXTENSIONS.md`, "Fork evaluation (K.C, from 2026-12-11)"). Rerun these scripts on the CI or release binaries of the candidate, not on local builds.

| File | Contents |
|---|---|
| `udp-unread-drop.patch` | Fix and its three Rust tests. Applies cleanly to upstream `5824834c0227e7f911206e7614799eb61b8f0ebf` and passes upstream's `rustfmt --check` |
| `upstream-issue-udp-retry-loop.md` | Draft report for erebe/wstunnel. Not posted |
| `kc_harness.py` | The K.C matrix: 15 loopback cases, plus measurements |
| `kcp_storm.py` | The three storm cases: one datagram, a burst of 10, and one datagram every 5 s |
| `kcp_concurrent.py` | Five allowed peers echoing while 50 refused peers a round hit a second listener; counts failed handshakes and the client's descriptors |
| `kc_leak.py` | Secret scan of server and client logs at WARN, INFO, DEBUG and TRACE: path prefix, basic credentials, a custom header, proxy credentials and raw JWT headers, plain and base64 |
| `kc_causes.py` | Tunnel attempts per refusal cause, read from the matrix's client logs |
| `kc_release.sh` | Checks a release archive and the binary in it against pinned hashes (default: the arm64 archive of `11.1.0-egresslab.1`), records the platform and page size, runs the four test scripts in private namespaces as the sudo caller, then `kc_causes.py` and `kc_verdict.py`; exits 1 unless the verdict passes |
| `kc_verdict.py` | PASS or FAIL per check on a `kc_release.sh` results directory, from the scripts' JSON and stop codes |

Run the scripts only in a disposable Linux guest. They need:
- `openssl`;
- `/proc`;
- `relay.test` and `other.test` mapped to 127.0.0.1 in `/etc/hosts`;
- free loopback ports 8443–8446, 41820, 41821, 51820 and 51821.

```
python3 -I -B kc_harness.py <wstunnel binary> <new run dir>
python3 -I -B kcp_storm.py <wstunnel binary> <new run dir>
python3 -I -B kcp_concurrent.py <wstunnel binary> <new run dir>
python3 -I -B kc_leak.py <wstunnel binary> <new run dir>
python3 -I -B kc_causes.py <matrix run dir>...
sudo bash kc_release.sh <release archive> <new results dir>
```

Evaluated on 2026-12-11. The binary was an arm64 musl build with jemalloc from upstream `main` `5824834`, built natively with `musl-gcc` and `CFLAGS_aarch64_unknown_linux_musl=-mno-outline-atomics`. It was not built with upstream's `cross`, so it is not release-equivalent.

| Binary | sha256 |
|---|---|
| unpatched control | `268a642cae8f19238620982afaa500cf565a5f34e409c46f9b46a66456e62472` |
| patched | `9230cfdc64df7ad4c65efc04e3388d98611a31121e41ba1a23c21b801761222c` |

- The patch that was built differs from `udp-unread-drop.patch` only in where `use std::mem::MaybeUninit;` sits.
- The binaries and logs stay on the build machine.
- Results are in `docs/TRANSPORT-EXTENSIONS.md`.
