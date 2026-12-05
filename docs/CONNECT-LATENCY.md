# CONNECT latency: where the time goes, and what could change (design, 2026-12-05)

A proposal for the user to decide on; nothing here touches the helper, a runtime or the reservation authority yet. The user asked for the whole project to be fast, the helper only where measurement shows a gain and in a pass they approve.

## Measured

A client's CONNECT through `serve-endpoint` (or the desktop app's endpoint) on Windows with a WSL2 runtime:

| Step | Where | Cost |
|---|---|---|
| Trust record read (`runtimes.json`) | controller | under 0.1 ms |
| `HelperInfo`: `wsl.exe --exec egresslab-helperctl helper-interface`, then `helper-info` for the installed helperctl, which predates `helper-interface` | controller → WSL | 112 to 146 ms per process (10 runs, p50 123 ms), so about 250 ms |
| Hold lookup (`ReservationAuthority.Lookup`): the whole journal parsed, every frame's signature verified | controller | 3.4 ms at 16 holds, 24 ms at 256, 364 ms at 4096 |
| Capability signed (DPAPI unprotect, ed25519) | controller | under 1 ms |
| `OpenProxyStream`: `wsl.exe --exec egresslab-helperctl proxy-stream` | controller → WSL | about 120 ms |
| Wait for a traffic window (`window_wait`) | helper | p90 5 to 8 s, up to 11 s in the soak runs |
| Worker start, connect | helper | under 0.1 s; the connect itself the destination's |

## Done in the controller (2026-12-05, no change to any format or check)

- **The hold lookup parses a journal once per content.** The journal is still locked, flushed and read whole on every lookup; only bytes with the same SHA-256 reuse the earlier parse, so a damaged journal is refused as before. 1.7 ms at 16 holds, 2.7 ms at 256, 26 ms at 4096 (the rest is the authority folder's canonical-path and same-file checks, kept). Writes still parse the journal in full.
- **One process for `HelperInfo` with the installed helperctl.** A helper whose helperctl refused `helper-interface` while its `helper-info` still carried the interface level is asked `helper-info` alone, as long as the same helper ID answers with a level. A newer helperctl prints level 0 in `helper-info`, so a level of 0, another helper ID or a refused `helper-info` runs the full sequence again in the same call. The answer is always the one the full sequence gives.

The controller's share of a CONNECT is now about 2 ms plus two `wsl.exe` processes (about 250 ms), before the helper's window.

## Options that need the user's decision

### 1. Reuse `HelperInfo` between CONNECTs (controller only; saves about 120 ms per CONNECT)

Today every CONNECT asks the helper who it is, so that the capability names the helper epoch that prepared the hold. The capability is checked again by the helper: it refuses one that names another helper ID or key. A cached answer could therefore only produce a capability the helper refuses, never one it accepts wrongly.

- **Proposal:** keep the last answer per runtime for a short time (say 30 s), drop it on any refusal from the helper, and ask again once before failing the CONNECT. Keep re-reading the trust record on every CONNECT, so that `untrust-runtime` still stops new streams at once.
- **What changes:** after a helper restart, the first CONNECT can be refused and retried (one extra process), and the controller learns of the restart from the refusal rather than before signing. `ListenProxy`'s documented "the runtime's current helper epoch" check becomes the helper's alone for up to 30 s.

### 2. One helperctl process for many streams (helperctl and controller; saves about 120 ms per CONNECT)

Each stream starts `wsl.exe`, which starts helperctl, which opens one connection to the helper's socket and relays the stream. A long-lived `helperctl proxy-mux` per runtime could carry many streams over its stdin and stdout, framed, and still open one helper connection per stream with that stream's own capability.

- **What stays:** the helper and its IPC are unchanged; every stream still presents its own capability, which the helper consumes; helperctl is the unprivileged client.
- **What changes:** a new frame format between the controller and helperctl, a mux mode in helperctl, and a new helperctl in each runtime (installed by the runtime's install step, which needs the user's OK on this machine). A crashed mux ends every stream it carried; the controller would restart it and the clients reconnect.

### 3. Shorter waits for a traffic window (helper; the largest cost)

How the window works now (`proxy_stream_linux.go`): the keeper chains windows of at most 10 s (bounded by fresh monitoring health), holds each for 6 s, waits 250 ms, and opens the next. A window admits a new dial only while 6 s of it are left (the agent's 4 s dial timeout and a 2 s reserve), so dials start only in about its first 4 s; a request arriving later waits for the next window. The gate also closes while the egress monitor probes, which can take up to 10 s.

Before changing anything, measure which part of `window_wait` is which, from the dial trace (`window_left` at take, `scripts/soak/dial-trace-summary.py`) and the monitor's check times in the helper log: the gap between windows, a window's setup, or a monitor probe.

- **3a. Admit dials later in a window.** The worker's own connect limit is 3 s; the helper's 4 s also covers the worker's start (under 0.1 s measured). A 3.5 s dial timeout and the same 2 s reserve would admit dials for one more half second per window. Low risk: every dial still ends before the window's deadline.
- **3b. Open the next window before a request waits for it.** While streams remain, the keeper could open the next window as soon as the current one stops admitting (still never two at once for one namespace), instead of holding the current one to 6 s. Same security property: traffic flows only inside a window opened on fresh monitoring health.
- **3c. Longer windows or fewer monitor checks.** Not proposed: the window length and the monitor's period bound how long traffic could flow after the exit address changed. Any change here needs its own security argument and a soak run.

## Order proposed

1. Measure the parts of `window_wait` on WSL from an existing or new dial trace (read-only; no new hold).
2. Option 1, if accepted: controller only, with tests for the stale answer and the retry.
3. Option 3a or 3b, whichever the measurement points at, in the helper pass the user approves, validated by a soak run on a test runtime.
4. Option 2 last: it changes helperctl and needs a runtime install.
