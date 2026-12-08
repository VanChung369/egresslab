# CONNECT latency: where the time goes, and what could change (design, 2026-12-05)

A proposal awaiting a decision. Nothing here touches the helper, a runtime or the reservation authority yet. Helper changes are made only where measurement shows a gain, in a separately approved pass.

## Measured

A client's CONNECT through `serve-endpoint` (or the desktop app's endpoint) on Windows with a WSL2 runtime:

| Step | Where | Cost |
|---|---|---|
| Trust record read (`runtimes.json`) | controller | under 0.1 ms |
| `HelperInfo`: `wsl.exe --exec egresslab-helperctl helper-interface`, then `helper-info` (the installed helperctl predates `helper-interface`) | controller → WSL | 112 to 146 ms per process (10 runs, p50 123 ms), so about 250 ms |
| Hold lookup (`ReservationAuthority.Lookup`): whole journal parsed, every frame's signature verified | controller | 3.4 ms at 16 holds, 24 ms at 256, 364 ms at 4096 |
| Capability signed (DPAPI unprotect, ed25519) | controller | under 1 ms |
| `OpenProxyStream`: `wsl.exe --exec egresslab-helperctl proxy-stream` | controller → WSL | about 120 ms |
| Wait for a traffic window (`window_wait`) | helper | p90 5 to 8 s, up to 11 s in the soak runs |
| Worker start, connect | helper | under 0.1 s, plus the destination's connect time |

## Done in the controller (no format or check changed)

- **Hold lookup parses a journal once per content.**
  - Every lookup still locks, flushes and reads the whole journal; only bytes with the same SHA-256 reuse the earlier parse, so a damaged journal is refused as before.
  - Now 1.7 ms at 16 holds, 2.7 ms at 256, 26 ms at 4096 (the rest is the authority folder's canonical-path and same-file checks, kept).
  - Writes still parse in full.
- **One `HelperInfo` process with the installed helperctl.**
  - A helper whose helperctl refused `helper-interface` while its `helper-info` carried the level is asked `helper-info` alone, while the same helper ID answers with a level.
  - A level of 0 (printed by a newer helperctl), another helper ID or a refused `helper-info` reruns the full sequence in the same call, so the answer always equals the full sequence's.

The controller's share is now about 2 ms plus two `wsl.exe` processes (about 250 ms), before the helper's window.

## Options to decide

### 1. Reuse `HelperInfo` between CONNECTs (controller only; saves about 120 ms per CONNECT)

Every CONNECT asks the helper who it is, so the capability names the helper epoch that prepared the hold. The helper re-checks the capability and refuses one naming another helper ID or key, so a cached answer can only produce a capability the helper refuses, never one it wrongly accepts.

- **Proposal:** cache the last answer per runtime briefly (say 30 s), drop it on any helper refusal, and ask again once before failing the CONNECT. Still re-read the trust record on every CONNECT, so `untrust-runtime` stops new streams at once.
- **What changes:** after a helper restart the first CONNECT can be refused and retried (one extra process); the controller learns of the restart from the refusal, not before signing. `ListenProxy`'s documented "the runtime's current helper epoch" check becomes the helper's alone for up to 30 s.

### 2. One helperctl process for many streams (helperctl and controller; saves about 120 ms per CONNECT)

Today each stream starts `wsl.exe`, which starts helperctl, which opens one helper socket connection and relays the stream. A long-lived `helperctl proxy-mux` per runtime could carry many framed streams over stdin and stdout, still opening one helper connection per stream with that stream's own capability.

- **What stays:** the helper and its IPC; each stream presents its own capability, which the helper consumes; helperctl stays the unprivileged client.
- **What changes:** a frame format between the controller and helperctl, a mux mode in helperctl, and a new helperctl in each runtime (via the runtime's install step, which needs approval on this machine). A crashed mux ends all its streams; the controller restarts it and clients reconnect.

### 3. Shorter waits for a traffic window (helper; the largest cost)

Today (`proxy_stream_linux.go`) the keeper chains windows of at most 10 s (bounded by fresh monitoring health): it holds each for 6 s, waits 250 ms and opens the next.
A window admits a new dial only while 6 s of it remain (the agent's 4 s dial timeout plus a 2 s reserve), so dials start only in its first 4 s or so; a later request waits for the next window.
The gate also closes while the egress monitor probes, which can take up to 10 s.

First measure which part of `window_wait` dominates (gap between windows, window setup, or monitor probe), from the dial trace (`window_left` at take, `scripts/soak/dial-trace-summary.py`) and the monitor's check times in the helper log.

- **3a. Admit dials later in a window.** The worker's own connect limit is 3 s; the helper's 4 s also covers the worker's start (under 0.1 s measured). A 3.5 s dial timeout with the same 2 s reserve admits dials for half a second more per window. Low risk: every dial still ends before the window's deadline.
- **3b. Open the next window before a request waits for it.** While streams remain, open the next window as soon as the current one stops admitting (still never two at once per namespace), instead of holding it to 6 s. Same security property: traffic flows only inside a window opened on fresh monitoring health.
- **3c. Longer windows or fewer monitor checks.** Not proposed: window length and monitor period bound how long traffic could flow after the exit address changed. Any change needs its own security argument and a soak run.

## Proposed order

1. Measure the parts of `window_wait` on WSL from an existing or new dial trace (read-only; no new hold).
2. Option 1, if accepted: controller only, with tests for the stale answer and the retry.
3. Option 3a or 3b, whichever the measurement points to, in an approved helper pass, validated by a soak run on a test runtime.
4. Option 2 last: it changes helperctl and needs a runtime install.

## J2 measurement

Compare Single-hop and Double-hop with the same build, host, destination and workload.
Measure trust reads, journal lookup and signing on the controller. Record the runtime
process startup and IPC separately from the helper's window wait and kernel verification.
The dial trace records worker startup and TCP connect. The curl row records TLS
completion and total transfer time.

```bash
python3 scripts/soak/dial-trace-summary.py \
  --lines "$FIRST_LINE:$LAST_LINE" --destination-port "$ORIGIN_PORT" \
  --json "$OUTPUT/dial-summary.json" "$HELPER_LOG"
```

Keep p50, p95, p99, max and sample counts by result. Curl's proxy connect time and
TLS-completion time describe client-observed milestones. The helper trace and
controller timings determine how much of that interval each layer accounts for.
Use the [J2 workload procedure](DEV-LINUX-VM.md#j2-performance-capacity-churn-and-soak)
to match the compared phases.
