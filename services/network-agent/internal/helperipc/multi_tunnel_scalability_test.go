package helperipc

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// newScalableAdmittedProfiles admits slots tunnels, each with its own profile, namespace,
// generation, reservation and egress address (simulated only).
func newScalableAdmittedProfiles(t *testing.T, slots int) (*tunnelFixture, *multiProfileTestBackend, []isolationLease) {
	t.Helper()

	f := newTunnelFixture(t)
	f.labs.tunnelStates.maxSlots = slots

	backend := &multiProfileTestBackend{byNamespace: make(map[string]*fakeTrafficWindowBackend)}

	f.labs.tunnels = backend
	f.labs.multiProbes = backend
	f.labs.generationProbes = backend

	leases := make([]isolationLease, 0, slots)

	for i := range slots {
		lab := f.lab
		if i > 0 {
			lab = f.createLab(t, fmt.Sprintf("profile_%016x", i+1))
		}

		ip := netip.AddrFrom4([4]byte{8, 8, 4, byte(10 + i)})

		tunnel := newMultiProfileTestTunnel(ip)
		tunnel.window = 10 * time.Second
		backend.byNamespace[lab.Namespace] = tunnel

		if _, err := f.execute(f.connectRequestFor(lab)); err != nil {
			t.Fatal(err)
		}

		tunnel.generation = fmt.Sprintf("tunnelgen_%032x", i+1)

		lease := prepareIsolationLease(t, f, backend, lab, fmt.Sprintf("reservation_%032x", i+1))
		if lease.info.IPv4 != ip {
			t.Fatal("incorrect profile IP")
		}

		leases = append(leases, lease)
	}

	return f, backend, leases
}

func TestScalableLifecycleAdmission(t *testing.T) {
	for _, slots := range []int{1, 2, 4, 8} {
		t.Run(fmt.Sprint(slots), func(t *testing.T) {
			f, _, leases := newScalableAdmittedProfiles(t, slots)

			snapshot := f.labs.tunnelStates.published.Load()
			if snapshot == nil || len(snapshot.byProfile) != slots {
				t.Fatal("incorrect tunnel membership")
			}

			for _, lease := range leases {
				state := snapshot.byProfile[lease.info.ProfileID]
				if state != lease.state || state.preparedLease == nil {
					t.Fatal("incorrect lease ownership")
				}

				record := f.labs.candidateRetirementSnapshot(lease.info.ReservationNonce)
				if record == nil || record.retired {
					t.Fatal("invalid retirement record")
				}
			}

			extra := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: "profile_ffffffffffffffff"})
			before := f.backend.created

			if _, err := f.execute(extra); !errors.Is(err, errTunnelSlotBusy) {
				t.Fatalf("extra profile admitted: %v", err)
			}

			if f.backend.created != before {
				t.Fatal("refused request reached backend")
			}

			if err := f.verifier.Check(*extra.Capability, *extra.Intent); err != nil {
				t.Fatal("refusal consumed capability")
			}
		})
	}
}

// Every tunnel holds a traffic window at once; one profile's release leaves the others' windows,
// leases and generations alone.
func TestScalableConcurrentWindowsAndRelease(t *testing.T) {
	for _, slots := range []int{4, 8} {
		t.Run(fmt.Sprint(slots), func(t *testing.T) {
			f, backend, leases := newScalableAdmittedProfiles(t, slots)

			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)

			var wg sync.WaitGroup

			defer func() {
				cancel()
				wg.Wait()
			}()

			entered := make(chan int, slots)
			finish := make([]chan struct{}, slots)
			done := make([]chan error, slots)

			for i, lease := range leases {
				finish[i] = make(chan struct{})
				done[i] = make(chan error, 1)

				wg.Add(1)

				go func() {
					defer wg.Done()

					done[i] <- f.labs.WithPreparedTrafficWindow(ctx, lease.info.ReservationID, 1001,
						func(windowCtx context.Context) error {
							entered <- i

							select {
							case <-finish[i]:
								return nil
							case <-windowCtx.Done():
								return windowCtx.Err()
							}
						})
				}()
			}

			seen := make(map[int]bool)

			for range slots {
				select {
				case i := <-entered:
					if seen[i] {
						t.Fatal("duplicate window")
					}

					seen[i] = true

				case <-ctx.Done():
					t.Fatalf("only %d/%d windows opened", len(seen), slots)
				}
			}

			close(finish[0])

			if err := <-done[0]; err != nil {
				t.Fatal(err)
			}

			result, err := f.labs.revokeEgressLease(ctx, revokeRequest(t, f, leases[0].preparation), f.verifier,
				multiProbeTestRuntimeID)
			if err != nil || !result.GenerationRetired {
				t.Fatalf("release failed: %v", err)
			}

			for i := 1; i < slots; i++ {
				select {
				case err := <-done[i]:
					t.Fatalf("profile %d interrupted: %v", i, err)
				default:
				}
			}

			for i := 1; i < slots; i++ {
				close(finish[i])
			}

			for i := 1; i < slots; i++ {
				if err := <-done[i]; err != nil {
					t.Fatalf("profile %d: %v", i, err)
				}
			}

			wg.Wait()

			for i, lease := range leases {
				tunnel := backend.byNamespace[lease.info.Namespace]
				record := f.labs.candidateRetirementSnapshot(lease.info.ReservationNonce)

				if i == 0 {
					if tunnel.cleanups != 1 || tunnel.generation != "" || record == nil || !record.retired {
						t.Fatal("profile was not retired")
					}

					continue
				}

				if tunnel.cleanups != 0 || tunnel.generation != lease.info.TunnelGeneration ||
					lease.state.preparedLease == nil || record == nil || record.retired {
					t.Fatalf("profile %d lost isolation", i)
				}

				if err := f.labs.WithPreparedTrafficWindow(ctx, lease.info.ReservationID, 1001,
					func(context.Context) error { return nil }); err != nil {
					t.Fatalf("survivor %d: %v", i, err)
				}
			}
		})
	}
}

// A global block closes every data plane, and proves no retirement without a confirmed cleanup.
func TestScalableGlobalBlock(t *testing.T) {
	for _, slots := range []int{4, 8} {
		t.Run(fmt.Sprint(slots), func(t *testing.T) {
			f, _, leases := newScalableAdmittedProfiles(t, slots)

			planes := make([]*proxyPlane, slots)

			for i, lease := range leases {
				plane := newPreparedTestPlane(t, lease.state.preparedLease)
				lease.state.proxyPlane.Store(plane)
				planes[i] = plane
			}

			release, ok := f.labs.tryLockProfileOperationMode(leases[0].info.ProfileID, profileOperationLease)
			if !ok {
				t.Fatal("profile guard refused")
			}

			f.labs.blockNewAuthorizationLocked()
			release()

			if f.labs.safety.allowsAuthorization() {
				t.Fatal("authorization remained enabled")
			}

			for i, plane := range planes {
				if plane.ctx.Err() == nil {
					t.Fatalf("plane %d survived", i)
				}

				select {
				case <-plane.closed:
				default:
					t.Fatalf("plane %d not closed", i)
				}

				record := f.labs.candidateRetirementSnapshot(leases[i].info.ReservationNonce)
				if record == nil || record.retired {
					t.Fatal("block created retirement proof")
				}
			}
		})
	}
}
