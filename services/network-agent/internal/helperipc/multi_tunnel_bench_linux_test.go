//go:build linux

package helperipc

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func benchmarkEcho(conn *net.UnixConn, payload []byte) error {
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}

	if _, err := io.Copy(conn, bytes.NewReader(payload)); err != nil {
		return err
	}

	reply := make([]byte, len(payload))

	if _, err := io.ReadFull(conn, reply); err != nil {
		return err
	}

	if !bytes.Equal(payload, reply) {
		return fmt.Errorf("echo payload mismatch")
	}

	return nil
}

func requirePlanesDrained(t *testing.T, p *scalableProxyFixture) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for {
		drained := true

		for _, lease := range p.leases {
			if lease.state.proxyPlane.Load() != nil {
				drained = false
				break
			}
		}

		if drained {
			return
		}

		if time.Now().After(deadline) {
			t.Fatal("proxy plane did not drain")
		}

		time.Sleep(20 * time.Millisecond)
	}
}

func TestScalableProxyChurn(t *testing.T) {
	const (
		rounds      = 10
		streams     = 32
		payloadSize = 64 << 10
	)

	for _, slots := range []int{4, 8} {
		t.Run(fmt.Sprint(slots), func(t *testing.T) {
			p := newScalableProxyFixture(t, slots)

			ctx, cancel := context.WithCancel(context.Background())

			monitorDone := make(chan struct{})

			go func() {
				defer close(monitorDone)
				p.f.labs.RunEgressMonitor(ctx)
			}()

			t.Cleanup(func() {
				cancel()

				select {
				case <-monitorDone:
				case <-time.After(10 * time.Second):
					t.Error("monitor shutdown timed out")
				}
			})

			want := make([]int32, slots)

			for i := range want {
				want[i] = int32(streams / slots)
			}

			started := time.Now()

			for round := 0; round < rounds; round++ {
				caps := make([]helperauth.SignedCapability, streams)

				for i := range caps {
					caps[i] = p.capability(t, i%slots)
				}

				openStarted := time.Now()

				conns := p.openBatch(t, caps)

				openTime := time.Since(openStarted)

				p.requireCapacity(t, want)

				results := make(chan error, streams)
				relayStarted := time.Now()

				for i, conn := range conns {
					go func() {
						payload := bytes.Repeat([]byte{byte(i + 1)}, payloadSize)

						results <- benchmarkEcho(conn, payload)
					}()
				}

				var failed error

				for range conns {
					if err := <-results; err != nil {
						failed = err
					}
				}

				relayTime := time.Since(relayStarted)
				drainStarted := time.Now()

				for _, conn := range conns {
					_ = conn.Close()
				}

				if failed != nil {
					t.Fatal(failed)
				}

				p.requireCapacity(t, make([]int32, slots))

				requirePlanesDrained(t, p)

				drainTime := time.Since(drainStarted)

				if !p.f.labs.safety.allowsAuthorization() {
					t.Fatal("helper blocked during churn")
				}

				mbps := float64(streams*payloadSize*8) / relayTime.Seconds() / 1e6

				t.Logf("slots=%d round=%d open=%s relay=%s drain=%s echo_payload_mbps=%.2f",
					slots, round+1, openTime, relayTime, drainTime, mbps)
			}

			snapshot := p.f.labs.proxySlots.snapshot()

			if snapshot.total != 0 || len(snapshot.byProfile) != 0 {
				t.Fatal("stream capacity leaked")
			}

			t.Logf("slots=%d streams=%d elapsed=%s", slots, streams*rounds, time.Since(started))
		})
	}
}
