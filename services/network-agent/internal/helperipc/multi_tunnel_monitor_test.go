package helperipc

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"testing"
	"time"
)

func newScalableMonitorFixture(t *testing.T, slots int) (*tunnelFixture, *blockingMonitorBackend, []isolationLease) {
	t.Helper()

	f, backend, leases := newScalableAdmittedProfiles(t, slots)

	gated := &blockingMonitorBackend{
		multiProfileTestBackend: backend,
		blocked:                 make(map[string]bool),
		entered:                 make(chan string, slots*4),
		finish:                  make(chan struct{}),
	}

	f.labs.generationProbes = gated

	for _, lease := range leases {
		makeMonitorDue(lease)
	}

	return f, gated, leases
}

// Every profile's check runs at once, none twice and none beyond the slot limit. The faulted
// profiles, by a failed probe or a changed egress address, are cleaned up and retired each on its
// own; the healthy ones renew untouched.
func TestScalableMonitorCapacityAndFaultIsolation(t *testing.T) {
	for _, slots := range []int{4, 8} {
		for _, faults := range []int{0, slots / 2, slots} {
			t.Run(fmt.Sprintf("%d-slots-%d-faults", slots, faults), func(t *testing.T) {
				f, gated, leases := newScalableMonitorFixture(t, slots)

				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)

				var scheduler egressMonitorScheduler

				defer func() {
					cancel()
					scheduler.wait()
				}()

				beforeCalls := make([]int, slots)
				beforeHealth := make([]egressMonitorHealth, slots)
				profiles := make(map[string]int)

				for i, lease := range leases {
					namespace := lease.info.Namespace
					tunnel := gated.byNamespace[namespace]

					gated.blocked[namespace] = true
					profiles[lease.info.ProfileID] = i

					beforeCalls[i] = tunnel.calls
					beforeHealth[i] = lease.state.preparedLease.monitor

					if i >= faults {
						continue
					}

					if i%2 == 0 {
						tunnel.probeErr = errors.New("synthetic monitor failure")
					} else {
						tunnel.mutate = func(o *MultiProbeObservation) {
							ip := netip.MustParseAddr("8.8.8.8")
							o.IPv4 = ip

							for j := range o.Sources {
								o.Sources[j].IPv4 = ip
							}
						}
					}
				}

				results := make(chan monitorTestResult, slots*4+4)
				report := func(profileID string, err error) { results <- monitorTestResult{profileID, err} }

				if err := scheduler.dispatch(ctx, f.labs, report); err != nil {
					t.Fatal(err)
				}

				started := make(map[string]bool)

				for range slots {
					namespace := awaitMonitorStart(ctx, t, gated)
					if started[namespace] {
						t.Fatal("duplicate monitor worker")
					}

					started[namespace] = true
				}

				for _, lease := range leases {
					if !started[lease.info.Namespace] {
						t.Fatal("missing monitor worker")
					}
				}

				for range 2 {
					if err := scheduler.dispatch(ctx, f.labs, report); err != nil {
						t.Fatal(err)
					}
				}

				extra := &profileTunnelState{tunnelProfile: "profile_cccccccccccccccc",
					namespace: "egresslab-lab-cccccccccccccccc"}
				scheduler.start(ctx, f.labs, extra, report)

				close(gated.finish)
				scheduler.wait()

				if gated.starts.Load() != int32(slots) {
					t.Fatal("monitor capacity exceeded")
				}

				if len(results) != slots {
					t.Fatalf("expected %d reports, got %d", slots, len(results))
				}

				seen := make(map[string]bool)

				for range slots {
					result := <-results

					i, exists := profiles[result.profileID]
					if !exists || seen[result.profileID] {
						t.Fatal("unexpected monitor report")
					}

					seen[result.profileID] = true

					if i < faults {
						if !errors.Is(result.err, errLabFaulted) {
							t.Fatalf("profile %d was not faulted: %v", i, result.err)
						}
					} else if result.err != nil {
						t.Fatalf("healthy profile %d: %v", i, result.err)
					}
				}

				for i, lease := range leases {
					tunnel := gated.byNamespace[lease.info.Namespace]
					record := f.labs.candidateRetirementSnapshot(lease.info.ReservationNonce)

					if tunnel.calls != beforeCalls[i]+1 {
						t.Fatal("incorrect probe count")
					}

					if i < faults {
						if tunnel.cleanups != 1 || tunnel.generation != "" || lease.state.preparedLease != nil ||
							record == nil || !record.retired {
							t.Fatal("incomplete fault cleanup")
						}

						continue
					}

					p := lease.state.preparedLease

					if p == nil || !p.monitor.checkedAt.After(beforeHealth[i].checkedAt) || tunnel.cleanups != 0 ||
						tunnel.generation != lease.info.TunnelGeneration || record == nil || record.retired {
						t.Fatal("healthy profile was affected")
					}
				}

				if !f.labs.safety.allowsAuthorization() {
					t.Fatal("local faults caused a global block")
				}
			})
		}
	}
}

// One profile's probe hangs through three rounds while every other profile renews in each, and its
// fault, once the probe returns, crosses no profile boundary.
func TestScalableSlowMonitorIsolation(t *testing.T) {
	for _, slots := range []int{4, 8} {
		t.Run(fmt.Sprint(slots), func(t *testing.T) {
			f, gated, leases := newScalableMonitorFixture(t, slots)

			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)

			var scheduler egressMonitorScheduler

			defer func() {
				cancel()
				scheduler.wait()
			}()

			slow := leases[0]

			gated.blocked[slow.info.Namespace] = true
			gated.fault = errors.New("slow probe failed")

			results := make(chan monitorTestResult, slots*4+4)
			report := func(profileID string, err error) { results <- monitorTestResult{profileID, err} }

			beforeCalls := make(map[string]int)
			healthy := make(map[string]bool)

			for _, lease := range leases[1:] {
				healthy[lease.info.ProfileID] = true
				beforeCalls[lease.info.ProfileID] = gated.byNamespace[lease.info.Namespace].calls
			}

			for round := range 3 {
				if round > 0 {
					for _, lease := range leases[1:] {
						release, ok := f.labs.tryLockProfileOperationMode(lease.info.ProfileID, profileOperationLease)
						if !ok {
							t.Fatal("healthy profile remained busy")
						}

						makeMonitorDue(lease)
						release()
					}
				}

				if err := scheduler.dispatch(ctx, f.labs, report); err != nil {
					t.Fatal(err)
				}

				if round == 0 {
					if namespace := awaitMonitorStart(ctx, t, gated); namespace != slow.info.Namespace {
						t.Fatal("incorrect blocked profile")
					}
				}

				seen := make(map[string]bool)

				for range slots - 1 {
					result := awaitMonitorResult(ctx, t, results)
					if !healthy[result.profileID] || seen[result.profileID] || result.err != nil {
						t.Fatalf("unexpected monitor result: %+v", result)
					}

					seen[result.profileID] = true
				}

				if gated.starts.Load() != 1 {
					t.Fatal("duplicate slow monitor")
				}
			}

			close(gated.finish)

			result := awaitMonitorResult(ctx, t, results)
			if result.profileID != slow.info.ProfileID || !errors.Is(result.err, errLabFaulted) {
				t.Fatalf("incorrect fault: %+v", result)
			}

			scheduler.wait()

			if len(results) != 0 || gated.starts.Load() != 1 {
				t.Fatal("unexpected monitor workers")
			}

			slowRecord := f.labs.candidateRetirementSnapshot(slow.info.ReservationNonce)
			if slowRecord == nil || !slowRecord.retired || slow.state.preparedLease != nil ||
				gated.byNamespace[slow.info.Namespace].cleanups != 1 {
				t.Fatal("slow profile was not cleaned up")
			}

			for _, lease := range leases[1:] {
				tunnel := gated.byNamespace[lease.info.Namespace]

				if tunnel.calls != beforeCalls[lease.info.ProfileID]+3 {
					t.Fatal("independent renewal failed")
				}

				record := f.labs.candidateRetirementSnapshot(lease.info.ReservationNonce)

				if tunnel.cleanups != 0 || tunnel.generation != lease.info.TunnelGeneration ||
					lease.state.preparedLease == nil || record == nil || record.retired {
					t.Fatal("fault crossed profile boundary")
				}

				if err := f.labs.WithPreparedTrafficWindow(ctx, lease.info.ReservationID, 1001,
					func(context.Context) error { return nil }); err != nil {
					t.Fatalf("healthy window refused: %v", err)
				}
			}
		})
	}
}
