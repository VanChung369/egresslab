//go:build linux

package helperipc

import (
	"context"
	"io"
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

// fillSocket writes to conn until its peer's buffer is full, and returns how much it wrote.
func fillSocket(t *testing.T, conn *net.UnixConn) int {
	t.Helper()

	_ = conn.SetWriteDeadline(time.Now().Add(50 * time.Millisecond))
	defer func() { _ = conn.SetWriteDeadline(time.Time{}) }()

	total := 0
	chunk := make([]byte, 64<<10)

	for {
		n, err := conn.Write(chunk)
		total += n

		if err != nil {
			return total
		}
	}
}

// A request that was read but finds no slot gets an explicit LAB_BUSY and nothing done: a signed
// stream with the general pool full, even with the reserve free, before its capability is consumed;
// a control request with both pools full, before it runs. Its pending slot is held until it has
// answered, here while the answer waits for a full socket.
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

			opts := ServerOptions{Verifier: f.verifier, Labs: f.labs, ProxyUID: 1001,
				ProxyDial: func(context.Context, string, netip.AddrPort) (*net.TCPConn, error) {
					t.Error("a refused stream dialed")
					return nil, nil
				}}

			server, client := unixPair(t)

			pool := newPendingReadPool(slots)

			pending := pool.admit(context.Background(), server)
			if pending == nil {
				t.Fatal("pending slot unavailable")
			}

			filled := fillSocket(t, server)
			done := make(chan struct{})

			go func() {
				defer close(done)
				handle(context.Background(), server, uint32(os.Getuid()), opts, slots, pending)
			}()

			_ = client.SetDeadline(time.Now().Add(5 * time.Second))

			if err := WriteFrame(client, req); err != nil {
				t.Fatal(err)
			}

			for deadline := time.Now().Add(100 * time.Millisecond); time.Now().Before(deadline); {
				if release, free := slots.tryPending(); free {
					release()
					t.Fatal("the pending slot was given back before the answer")
				}

				time.Sleep(time.Millisecond)
			}

			if _, err := io.ReadFull(client, make([]byte, filled)); err != nil {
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

// An admitted control request hands its pending slot over to the reserve, and keeps the reserved
// slot while its answer waits for a full socket.
func TestServeHandsPendingOverToTheReserve(t *testing.T) {
	f, _, _, _ := newTrafficWindowFixture(t)

	slots := newConnectionSlots(1, 1, 1)
	_, _ = slots.tryStream()

	server, client := unixPair(t)

	pool := newPendingReadPool(slots)

	pending := pool.admit(context.Background(), server)
	if pending == nil {
		t.Fatal("pending slot unavailable")
	}

	filled := fillSocket(t, server)
	done := make(chan struct{})

	go func() {
		defer close(done)
		handle(context.Background(), server, uint32(os.Getuid()), ServerOptions{Verifier: f.verifier, Labs: f.labs},
			slots, pending)
	}()

	_ = client.SetDeadline(time.Now().Add(5 * time.Second))

	if err := WriteFrame(client, Request{Version: Version, Operation: OpHelperInfo}); err != nil {
		t.Fatal(err)
	}

	handedOver := false

	for deadline := time.Now().Add(2 * time.Second); !handedOver && time.Now().Before(deadline); {
		if release, free := slots.tryPending(); free {
			release()
			handedOver = true

			continue
		}

		time.Sleep(time.Millisecond)
	}

	select {
	case <-done:
		t.Fatal("answered before the socket was drained")
	default:
	}

	if !handedOver || len(slots.control) != 1 || len(slots.general) != 1 {
		t.Fatal("the pending slot was not handed over to the reserve")
	}

	if _, err := io.ReadFull(client, make([]byte, filled)); err != nil {
		t.Fatal(err)
	}

	var resp Response
	if err := ReadFrame(client, &resp); err != nil || resp.Operation != OpHelperInfo {
		t.Fatalf("answer: %+v %v", resp, err)
	}

	<-done

	if len(slots.pending) != 0 || len(slots.control) != 0 || len(slots.general) != 1 {
		t.Fatal("the reserved slot was kept, or another one freed")
	}
}
