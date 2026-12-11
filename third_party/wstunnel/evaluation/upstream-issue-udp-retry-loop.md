Title: UDP tunnel: one datagram makes the client retry a refused tunnel thousands of times a second

**Describe the bug**

With a `-L udp://` tunnel, when the server refuses the tunnel, a single datagram sent to the client's local UDP port makes the client request a new tunnel 3,000 to 3,900 times a second. It never backs off and kept going for the whole 30 s measured; no further datagrams were sent.

The server refused the tunnel in three ways, and all three loop:
- the destination is outside `--restrict-to`;
- the `--restrict-http-upgrade-path-prefix` value is missing or wrong;
- with mTLS, the server rejects the client certificate.

**To Reproduce**

- Version: wstunnel v11.1.0, the official `linux_arm64` release binary.
- Host: Ubuntu 24.04 aarch64 with 4 KiB pages; everything runs on loopback.
- Certificates come from a local test CA; the server certificate's SAN is `DNS:relay.test`, and `/etc/hosts` maps `relay.test` to 127.0.0.1.

Server:
```
WSTUNNEL_RESTRICT_HTTP_UPGRADE_PATH_PREFIX=<secret> \
wstunnel server wss://127.0.0.1:8443 --tls-certificate server.pem --tls-private-key server.key \
  --restrict-to 127.0.0.1:51820 --log-lvl INFO
```

Client, pointed at a destination the server does not allow:
```
SSL_CERT_FILE=ca.pem WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX=<secret> \
wstunnel client -L 'udp://127.0.0.1:41820:127.0.0.1:51821?timeout_sec=0' \
  --tls-verify-certificate --log-lvl INFO wss://relay.test:8443
```

Send one datagram:
```
python3 -c 'import socket; socket.socket(socket.AF_INET, socket.SOCK_DGRAM).sendto(b"one", ("127.0.0.1", 41820))'
```

**Observed**

- Over 30 s, measured in 5 s windows:
  - 15,000 to 18,500 failed tunnel attempts per window on the client;
  - about 54% of one CPU on the client and 42% on the server;
  - about 86 MB of log on each side.
- The client log holds as many `New UDP connection from 127.0.0.1:<port>` lines as handshake errors (`failed to do websocket handshake with the server`), all from one source port: 58 and 56 in a 400-line excerpt.
- The other two refusals behave the same way:
  - a missing or wrong path prefix: about 3,800 rejected upgrades a second on the server;
  - mTLS with no client certificate, or one from another CA: about 3,000 failures a second on the client.
- When the server port is closed, the client does back off: reconnects at 0.4, 0.8, 1.6 and 3.2 s.

**Expected behavior**

A refused tunnel is not retried in a tight loop. Either the datagram that triggered it is dropped, or the retries for that peer back off.

**Likely cause** (from reading `protocols/udp/server.rs` and `tunnel/client/client.rs`)

1. `run_server` finds a datagram's sender with `peek_sender()`, which does not consume the datagram.
2. For an unknown sender, it creates a `UdpStream` and yields it, and `run_tunnel` passes that stream to `connect_to_server`.
3. When the server refuses, `connect_to_server` returns an error and the stream is dropped without reading anything.
4. The stream's `PinnedDrop` queues the sender for deletion and notifies `has_read_data`.
5. The loop then removes the sender, peeks again, finds the same unread datagram, treats its sender as new, and starts another tunnel at once.

Because the datagram is never consumed, one datagram is enough to keep the loop going. This differs from the explanation in #452, which was that the client keeps receiving new data: here nothing new arrives, and the same datagram is replayed.

`tunnel/client/client.rs` and `protocols/udp/server.rs` are identical on `main` at 5824834. The client ran with `timeout_sec=0`. Reading the code, the failure path does not depend on that value, but the default was not tested.

**Possible fixes**

- When the tunnel fails, read and discard the pending datagram. A tested version of this is below.
- Back off per peer, as `run_reverse_tunnel` already does with `new_reconnect_delay`.

**A tested patch on 5824834**

- `UdpStream` records whether it has read anything.
- If it is dropped before its first read, it discards the head datagram of the shared socket, and only when the datagram's sender is its own peer. It does this with socket2 `peek_sender` and a 1-byte `recv_from`, before queueing the peer for deletion and notifying the server loop.
- Three new tests sit next to `test_udp_server`:
  - an unread drop yields no new connection until the peer sends again;
  - an unread drop leaves another peer's datagram queued;
  - a read-then-drop still keeps the next datagram.

  The first two fail without the change.

Built as arm64 musl with jemalloc, against a server that refuses the destination, counting the client's failed handshakes:

| Case | Before | After |
|---|---|---|
| One datagram, 30 s | 59,039 handshakes | 1 |
| Burst of 10 datagrams, 15 s | 33,479 | 10 |
| One datagram every 5 s, 30 s | 55,345 | 6 |

The result is one attempt per datagram, not a backoff. It was compiled and tested on Linux arm64 only.

The change, without the tests:

```diff
diff --git a/wstunnel/src/protocols/udp/server.rs b/wstunnel/src/protocols/udp/server.rs
index 384de7d..67d7be7 100644
--- a/wstunnel/src/protocols/udp/server.rs
+++ b/wstunnel/src/protocols/udp/server.rs
@@ -5,6 +5,7 @@ use parking_lot::RwLock;
 use pin_project::{pin_project, pinned_drop};
 use std::collections::HashMap;
 use std::future::Future;
 use std::io::{Error, ErrorKind};
+use std::mem::MaybeUninit;
 use std::net::{Ipv4Addr, Ipv6Addr, SocketAddr, SocketAddrV4, SocketAddrV6};
 use std::{io, task};
@@ -110,6 +111,7 @@ pub struct UdpStream {
     #[pin]
     watchdog_deadline: Option<Interval>,
     data_read_before_deadline: bool,
+    has_read: bool,
     has_been_notified: bool,
     #[pin]
     pending_notification: Option<Notified<'static>>,
@@ -120,6 +122,10 @@ pub struct UdpStream {
 #[pinned_drop]
 impl PinnedDrop for UdpStream {
     fn drop(self: Pin<&mut Self>) {
+        if !self.has_read {
+            discard_unread_datagram(&self.recv_socket, self.peer);
+        }
+
         if let Some(keys_to_delete) = self.keys_to_delete.upgrade() {
             keys_to_delete.write().push(self.peer);
         }
@@ -132,6 +138,18 @@ impl PinnedDrop for UdpStream {
     }
 }
 
+// A stream dropped before its first read leaves the datagram that created it queued. The server would
+// peek it again as a new connection and retry at once, so a refused tunnel loops without pause.
+fn discard_unread_datagram(socket: &UdpSocket, peer: SocketAddr) {
+    let socket = SockRef::from(socket);
+    if socket.peek_sender().ok().and_then(|addr| addr.as_socket()) != Some(peer) {
+        return;
+    }
+
+    let mut buf = [MaybeUninit::<u8>::uninit(); 1];
+    let _ = socket.recv_from(&mut buf);
+}
+
 impl UdpStream {
     fn new(
         recv_socket: Arc<UdpSocket>,
@@ -153,6 +171,7 @@ impl UdpStream {
             watchdog_deadline: watchdog_deadline
                 .map(|timeout| tokio::time::interval_at(tokio::time::Instant::now() + timeout, timeout)),
             data_read_before_deadline: false,
+            has_read: false,
             has_been_notified: false,
             pending_notification: None,
             io: io.clone(),
@@ -205,6 +224,7 @@ impl AsyncRead for UdpStream {
         let peer = ready!(project.recv_socket.poll_recv_from(cx, obuf))?;
         debug_assert_eq!(peer, *project.peer);
         *project.data_read_before_deadline = true;
+        *project.has_read = true;
 
         // re-arm notification
         let notified: Notified<'static> = unsafe { std::mem::transmute(project.io.has_data_to_read.notified()) };
```
