//go:build linux

package helperipc

import (
	"context"
	"net"
	"net/netip"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func unixPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()

	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	conns := make([]*net.UnixConn, 2)

	for i, fd := range fds {
		file := os.NewFile(uintptr(fd), "unixpair")

		conn, err := net.FileConn(file)
		_ = file.Close()

		if err != nil {
			t.Fatal(err)
		}

		conns[i] = conn.(*net.UnixConn)
		t.Cleanup(func() { _ = conn.Close() })
	}

	return conns[0], conns[1]
}

// A request that was read but finds no slot gets an explicit LAB_BUSY, its pending slot back, and
// nothing done: a signed stream with the general pool full, even with the reserve free, before its
// capability is consumed; a control request with both pools full, before it runs.
func TestServeAnswersBusyWhenFull(t *testing.T) {
	for _, mode := range []string{"control", "stream"} {
		t.Run(mode, func(t *testing.T) {
			f, _, _, lease := newTrafficWindowFixture(t)

			req := Request{Version: Version, Operation: OpHelperInfo}

			slots := newConnectionSlots(1, 1, 1)
			_, _ = slots.tryStream()

			reserved := 1
			if mode == "stream" {
				binding, err := prepareLeaseIntent(lease.CandidateInfo, lease.AuthorityID, lease.ReservationID)
				if err != nil {
					t.Fatal(err)
				}

				intent, err := helperauth.NewOpenProxyStreamIntent(binding, testProxyDestination)
				if err != nil {
					t.Fatal(err)
				}

				req = f.mint(intent)
				reserved = 0
			} else {
				_, _ = slots.tryControl()
			}

			releasePending, _ := slots.tryPending()

			opts := ServerOptions{Verifier: f.verifier, Labs: f.labs, ProxyUID: 1001,
				ProxyDial: func(context.Context, string, netip.AddrPort) (*net.TCPConn, error) {
					t.Error("a refused stream dialed")
					return nil, nil
				}}

			server, client := unixPair(t)
			done := make(chan struct{})

			go func() {
				defer close(done)
				handle(context.Background(), server, uint32(os.Getuid()), opts, slots, releasePending)
			}()

			_ = client.SetDeadline(time.Now().Add(5 * time.Second))

			if err := WriteFrame(client, req); err != nil {
				t.Fatal(err)
			}

			if mode == "stream" {
				var ack ProxyStreamAck
				if err := ReadFrame(client, &ack); err != nil || ack.OK || ack.Code != CodeLabBusy {
					t.Fatalf("stream answer: %+v %v", ack, err)
				}
			} else {
				var resp Response
				if err := ReadFrame(client, &resp); err != nil || resp.OK || resp.Code != CodeLabBusy ||
					resp.Operation != OpHelperInfo {
					t.Fatalf("control answer: %+v %v", resp, err)
				}
			}

			<-done

			if len(slots.pending) != 0 || len(slots.general) != 1 || len(slots.control) != reserved {
				t.Fatal("a refused connection kept or freed the wrong slot")
			}

			if mode == "stream" && f.verifier.Check(*req.Capability, *req.Intent) != nil {
				t.Fatal("a refusal for capacity consumed the capability")
			}
		})
	}
}
