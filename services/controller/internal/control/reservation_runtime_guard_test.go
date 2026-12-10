package control

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func withRuntimeState(t testing.TB, trust ReservationContext) ReservationContext {
	t.Helper()

	dir := t.TempDir()
	if _, err := UpdateRuntimeState(dir, func(state *RuntimeState) error {
		if err := state.Trust(trust.Runtime); err != nil {
			return err
		}
		return state.SetBinding(trust.Binding)
	}); err != nil {
		t.Fatal(err)
	}

	trust.RuntimeStateDir = dir

	return trust
}

func changeRuntimeState(t testing.TB, dir string, change func(*RuntimeState) error) {
	t.Helper()

	if _, err := UpdateRuntimeState(dir, change); err != nil {
		t.Fatal(err)
	}
}

func journalFileBytes(t testing.TB, journal reservationJournalSpec) []byte {
	t.Helper()

	path, err := reservationJournalPath(journal.directory)
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func requireNoNewHold(t testing.TB, authority *ReservationAuthority, journal reservationJournalSpec, before []byte) {
	t.Helper()

	if items, err := authority.List(); err != nil || len(items) != 0 {
		t.Fatalf("holds after a refused commit: %+v, %v", items, err)
	}

	if !bytes.Equal(journalFileBytes(t, journal), before) {
		t.Fatal("journal changed")
	}
}

func newGuardAdmission(t *testing.T) (*ReservationAuthority, reservationJournalSpec, candidateAdmission, string) {
	t.Helper()

	_, authority, _ := newTestAuthority(t)

	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}

	admission := testReservationAdmission(t, 1, 1, 1, "8.8.4.4", reservationTestBase)
	trust := withRuntimeState(t, ReservationContext{Runtime: admission.runtime, Binding: admission.binding})

	return authority, journal, admission, trust.RuntimeStateDir
}

func guardClock() time.Time { return reservationTestBase.Add(11 * time.Second) }

func TestReservationCommitChecksRuntimeOwnership(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*RuntimeState, candidateAdmission) error
		want   error
	}{
		{name: "unchanged"},
		{name: "runtime untrusted", want: ErrReservationRuntimeChanged,
			change: func(s *RuntimeState, a candidateAdmission) error { return s.Untrust(a.runtime.ID) }},
		{name: "runtime key changed", want: ErrReservationRuntimeChanged,
			change: func(s *RuntimeState, a candidateAdmission) error {
				rt := a.runtime
				rt.PublicKeySHA256 = strings.Repeat("cd", 32)
				return s.Trust(rt)
			}},
		{name: "runtime target changed", want: ErrReservationRuntimeChanged,
			change: func(s *RuntimeState, a candidateAdmission) error {
				rt := a.runtime
				rt.Target = "Ubuntu-99"
				if err := s.Untrust(rt.ID); err != nil {
					return err
				}
				if err := s.Trust(rt); err != nil {
					return err
				}
				return s.SetBinding(a.binding)
			}},
		{name: "runtime untrusted and trusted again", want: ErrReservationRuntimeChanged,
			change: func(s *RuntimeState, a candidateAdmission) error {
				rt := a.runtime
				rt.TrustedAt = rt.TrustedAt.Add(time.Second)
				if err := s.Untrust(rt.ID); err != nil {
					return err
				}
				if err := s.Trust(rt); err != nil {
					return err
				}
				return s.SetBinding(a.binding)
			}},
		{name: "binding removed", want: ErrReservationBindingChanged,
			change: func(s *RuntimeState, a candidateAdmission) error {
				s.RemoveBinding(a.profile.ID)
				return nil
			}},
		{name: "namespace changed", want: ErrReservationBindingChanged,
			change: func(s *RuntimeState, a candidateAdmission) error {
				b := a.binding
				b.Namespace = "egresslab-lab-00000000000000ff"
				return s.SetBinding(b)
			}},
		{name: "helper epoch changed", want: ErrReservationBindingChanged,
			change: func(s *RuntimeState, a candidateAdmission) error {
				b := a.binding
				b.HelperEpoch = "helper_" + strings.Repeat("ff", 16)
				return s.SetBinding(b)
			}},
		{name: "binding rewritten", want: ErrReservationBindingChanged,
			change: func(s *RuntimeState, a candidateAdmission) error {
				b := a.binding
				b.UpdatedAt = b.UpdatedAt.Add(time.Second)
				return s.SetBinding(b)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authority, journal, admission, dir := newGuardAdmission(t)
			if tc.change != nil {
				changeRuntimeState(t, dir, func(s *RuntimeState) error { return tc.change(s, admission) })
			}
			before := journalFileBytes(t, journal)

			hold, err := reserveDurableEgressJournalForRuntime(t.Context(), journal, admission, dir, guardClock)

			if tc.want == nil {
				items, listErr := authority.List()
				if err != nil || listErr != nil || len(items) != 1 || items[0].ID != hold.ID {
					t.Fatalf("unchanged ownership: %v, %+v, %v", err, items, listErr)
				}
				return
			}
			if !errors.Is(err, tc.want) || hold.ID != "" {
				t.Fatalf("got %+v, %v; want %v", hold, err, tc.want)
			}
			requireNoNewHold(t, authority, journal, before)
		})
	}
}

func TestReservationCommitNeedsRuntimeState(t *testing.T) {
	for _, tc := range []struct {
		name string
		dir  func(t *testing.T, dir string) string
		want error
	}{
		{name: "relative folder", want: ErrReservationUnavailable,
			dir: func(*testing.T, string) string { return "relative" }},
		{name: "no runtime state", want: ErrReservationRuntimeChanged,
			dir: func(t *testing.T, _ string) string { return t.TempDir() }},
		{name: "damaged runtime state", want: ErrInvalidState,
			dir: func(t *testing.T, dir string) string {
				if err := os.WriteFile(dir+"/"+RuntimeStateFile, []byte(`{"version":1,"runtimes":[],"bindings":[]}{}`),
					0o600); err != nil {
					t.Fatal(err)
				}
				return dir
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authority, journal, admission, dir := newGuardAdmission(t)
			before := journalFileBytes(t, journal)

			if _, err := reserveDurableEgressJournalForRuntime(t.Context(), journal, admission, tc.dir(t, dir),
				guardClock); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			requireNoNewHold(t, authority, journal, before)
		})
	}

	t.Run("damaged journal", func(t *testing.T) {
		_, journal, admission, dir := newGuardAdmission(t)
		path, err := reservationJournalPath(journal.directory)
		if err != nil {
			t.Fatal(err)
		}
		data := journalFileBytes(t, journal)
		data[len(data)-1] ^= 0xff
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := reserveDurableEgressJournalForRuntime(t.Context(), journal, admission, dir,
			guardClock); !errors.Is(err, ErrReservationJournalCorrupt) {
			t.Fatalf("damaged journal: %v", err)
		}
		if !bytes.Equal(journalFileBytes(t, journal), data) {
			t.Fatal("damaged journal changed")
		}
	})

	t.Run("workflow without a data folder", func(t *testing.T) {
		_, authority, _ := newTestAuthority(t)
		journal, err := authority.journal()
		if err != nil {
			t.Fatal(err)
		}
		transport, trust, signer := newReservationFlowFixture(t, 1, "8.8.4.4")
		trust.RuntimeStateDir = ""

		if _, err := reserveVerifiedEgressJournalAt(t.Context(), journal, transport, signer, trust,
			transport.clock); !errors.Is(err, ErrReservationUnavailable) || len(transport.calls) != 0 || signer.signs != 0 {
			t.Fatalf("got %v after %v and %d signatures", err, transport.calls, signer.signs)
		}
	})
}

type candidateHookTransport struct {
	*reservationFlowTransport
	afterProbe, afterCandidate func()
}

func (f candidateHookTransport) ProbeEgressMulti(ctx context.Context, profileID, namespace string,
	capability LabCapability) (LabMultiProbeInfo, error) {
	info, err := f.reservationFlowTransport.ProbeEgressMulti(ctx, profileID, namespace, capability)
	f.afterProbe()
	return info, err
}

func (f candidateHookTransport) ReserveEgressCandidate(ctx context.Context, profileID, namespace string,
	capability LabCapability) (LabCandidateInfo, error) {
	receipt, err := f.reservationFlowTransport.ReserveEgressCandidate(ctx, profileID, namespace, capability)
	f.afterCandidate()
	return receipt, err
}

func TestUntrustAfterCandidateRefusesCommit(t *testing.T) {
	_, authority, _ := newTestAuthority(t)
	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}
	fixture, trust, signer := newReservationFlowFixture(t, 1, "8.8.4.4")
	before := journalFileBytes(t, journal)

	transport := candidateHookTransport{reservationFlowTransport: fixture,
		afterProbe: func() {
			handle, err := journal.open()
			if err != nil {
				t.Fatalf("journal locked across the probe: %v", err)
			}
			_ = handle.Close()

			lock, err := lockRuntimeStateWithin(trust.RuntimeStateDir, 0)
			if err != nil {
				t.Fatalf("runtimes.lock held across the probe: %v", err)
			}
			_ = lock.Close()
		},
		afterCandidate: func() {
			changeRuntimeState(t, trust.RuntimeStateDir, func(s *RuntimeState) error { return s.Untrust(trust.Runtime.ID) })
		},
	}

	_, err = reserveVerifiedEgressJournalAt(t.Context(), journal, transport, signer, trust, fixture.clock)
	if !errors.Is(err, ErrReservationRuntimeChanged) ||
		!slices.Equal(fixture.calls, []string{"target", "probe", "candidate"}) {
		t.Fatalf("got %v after %v", err, fixture.calls)
	}
	requireNoNewHold(t, authority, journal, before)
}

func TestCommittedHoldRefusesUntrust(t *testing.T) {
	authority, journal, admission, dir := newGuardAdmission(t)
	if _, err := reserveDurableEgressJournalForRuntime(t.Context(), journal, admission, dir, guardClock); err != nil {
		t.Fatal(err)
	}
	state := journalFileBytes(t, journal)
	runtimes, err := os.ReadFile(dir + "/" + RuntimeStateFile)
	if err != nil {
		t.Fatal(err)
	}

	err = untrustUnheld(authority, dir, admission.runtime.ID)
	if !errors.Is(err, ErrRuntimeReservationsHeld) {
		t.Fatalf("untrust with a hold: %v", err)
	}

	after, err := os.ReadFile(dir + "/" + RuntimeStateFile)
	if err != nil || !bytes.Equal(after, runtimes) || !bytes.Equal(journalFileBytes(t, journal), state) {
		t.Fatalf("state changed: %v", err)
	}
}

func TestReservationCommitHoldsRuntimeLockUntilAppend(t *testing.T) {
	authority, journal, admission, dir := newGuardAdmission(t)

	reads, free := 0, 0
	clock := func() time.Time {
		reads++
		if lock, err := lockRuntimeStateWithin(dir, 0); err == nil {
			free++
			_ = lock.Close()
		}
		return guardClock()
	}

	if _, err := reserveDurableEgressJournalForRuntime(t.Context(), journal, admission, dir, clock); err != nil {
		t.Fatal(err)
	}
	if items, err := authority.List(); err != nil || len(items) != 1 || reads == 0 || free != 0 {
		t.Fatalf("holds %d (%v), %d clock reads, %d with runtimes.lock free", len(items), err, reads, free)
	}
}

func waitForJournalWriter(t *testing.T, journal reservationJournalSpec, done <-chan error) (error, bool) {
	t.Helper()

	path, err := reservationJournalPath(journal.directory)
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			return err, false
		default:
		}

		file, err := openLockedReservationFile(path, false, true)
		if errors.Is(err, ErrReservationBusy) {
			return nil, true
		}
		if err != nil {
			t.Fatal(err)
		}
		_ = file.Close()
		time.Sleep(2 * time.Millisecond)
	}

	t.Fatal("the commit never took the journal lock")
	return nil, false
}

func TestReservationCommitWaitsForRuntimeLock(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"untrusted while waiting", ErrReservationRuntimeChanged},
		{"candidate expired while waiting", ErrReservationCandidateExpired},
		{"canceled while waiting", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for attempt := 0; ; attempt++ {
				if attempt == 20 {
					t.Fatal("the probe kept colliding with the commit")
				}
				if blockedCommit(t, tc.name, tc.want) {
					return
				}
			}
		})
	}

	t.Run("runtime state stays locked", func(t *testing.T) {
		previous := reservationRuntimeLockWait
		reservationRuntimeLockWait = 100 * time.Millisecond
		t.Cleanup(func() { reservationRuntimeLockWait = previous })

		authority, journal, admission, dir := newGuardAdmission(t)
		before := journalFileBytes(t, journal)
		lock, err := lockRuntimeState(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()

		if _, err := reserveDurableEgressJournalForRuntime(t.Context(), journal, admission, dir,
			guardClock); !errors.Is(err, ErrRuntimeStateBusy) {
			t.Fatalf("got %v", err)
		}
		requireNoNewHold(t, authority, journal, before)
	})
}

func blockedCommit(t *testing.T, name string, want error) bool {
	t.Helper()

	authority, journal, admission, dir := newGuardAdmission(t)
	before := journalFileBytes(t, journal)

	var at atomic.Int64
	at.Store(guardClock().UnixNano())
	clock := func() time.Time { return time.Unix(0, at.Load()).UTC() }

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	lock, err := lockRuntimeState(dir)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := reserveDurableEgressJournalForRuntime(ctx, journal, admission, dir, clock)
		done <- err
	}()

	early, waiting := waitForJournalWriter(t, journal, done)
	if !waiting {
		_ = lock.Close()
		if errors.Is(early, ErrReservationBusy) {
			return false
		}
		t.Fatalf("commit ended before waiting: %v", early)
	}

	switch name {
	case "untrusted while waiting":
		state, err := LoadRuntimeState(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := state.Untrust(admission.runtime.ID); err != nil {
			t.Fatal(err)
		}
		if err := state.save(); err != nil {
			t.Fatal(err)
		}
	case "candidate expired while waiting":
		at.Store(reservationTestBase.Add(10 * time.Minute).UnixNano())
	case "canceled while waiting":
		cancel()
	}

	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}

	if err := <-done; !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
	requireNoNewHold(t, authority, journal, before)

	return true
}

func TestEveryAdmissionPathChecksRuntimeOwnership(t *testing.T) {
	everyAdmissionPath(t, ErrReservationRuntimeChanged, func(t *testing.T, _ *ReservationAuthority, trust ReservationContext) {
		changeRuntimeState(t, trust.RuntimeStateDir, func(s *RuntimeState) error { return s.Untrust(trust.Runtime.ID) })
	})
}

func everyAdmissionPath(t *testing.T, want error, block func(*testing.T, *ReservationAuthority, ReservationContext)) {
	check := func(t *testing.T, err error, calls []string, authority *ReservationAuthority) {
		t.Helper()
		if !errors.Is(err, want) || slices.Contains(calls, "prepare") || len(calls) == 0 {
			t.Fatalf("got %v after %v", err, calls)
		}
		if items, err := authority.List(); err != nil || len(items) != 0 {
			t.Fatalf("holds: %+v, %v", items, err)
		}
	}

	t.Run("single-hop reservation", func(t *testing.T) {
		_, authority, _ := newTestAuthority(t)
		journal, err := authority.journal()
		if err != nil {
			t.Fatal(err)
		}
		transport, trust, signer := newReservationFlowFixture(t, 1, "8.8.4.4")
		block(t, authority, trust)
		_, err = reserveVerifiedEgressJournalAt(t.Context(), journal, transport, signer, trust, transport.clock)
		check(t, err, transport.calls, authority)
	})

	t.Run("single-hop preparation", func(t *testing.T) {
		_, authority, _ := newTestAuthority(t)
		transport, trust, signer := newSameRuntimePreparation(t, authority, 1, 1, "8.8.4.4")
		block(t, authority, trust)
		_, err := authority.reserveAndPrepareEgressAt(t.Context(), transport, signer, trust, transport.clock)
		check(t, err, transport.calls, authority)
	})

	t.Run("double-hop reservation", func(t *testing.T) {
		_, authority, signer := newTestAuthority(t)
		journal, err := authority.journal()
		if err != nil {
			t.Fatal(err)
		}
		a := testRouteReservationAdmission(t, 1, "8.8.8.8", "8.8.4.4", reservationTestBase)
		transport := &routeReservationFlowTransport{reservationFlowTransport{fixture: a, now: reservationTestBase}}
		trust := withRuntimeState(t, ReservationContext{Profile: a.profile, Binding: a.binding, Runtime: a.runtime,
			Helper: a.helper, Lab: a.lab})
		block(t, authority, trust)
		_, err = reserveVerifiedEgressJournalAt(t.Context(), journal, transport, signer, trust, transport.clock)
		check(t, err, transport.calls, authority)
	})

	for _, monitored := range []bool{false, true} {
		name := "double-hop preparation"
		if monitored {
			name = "monitored route preparation"
		}
		t.Run(name, func(t *testing.T) {
			_, authority, signer := newTestAuthority(t)
			a := testRouteReservationAdmission(t, 1, "8.8.8.8", "8.8.4.4", reservationTestBase)
			a.helper.Interface = LabRouteMonitorInterface
			transport := &routePreparationFlowTransport{authority: authority,
				routeReservationFlowTransport: routeReservationFlowTransport{
					reservationFlowTransport{fixture: a, now: reservationTestBase},
				}}
			trust := withRuntimeState(t, ReservationContext{Profile: a.profile, Binding: a.binding, Runtime: a.runtime,
				Helper: a.helper, Lab: a.lab})
			block(t, authority, trust)
			var err error
			if monitored {
				_, err = authority.validateMonitoredRouteAt(t.Context(), transport, signer, trust, transport.clock)
			} else {
				_, err = authority.reserveAndPrepareRouteEgressAt(t.Context(), transport, signer, trust, transport.clock)
			}
			check(t, err, transport.calls, authority)
		})
	}

	for _, prepare := range []bool{false, true} {
		name := "route rebuild"
		if prepare {
			name = "route rebuild with preparation"
		}
		t.Run(name, func(t *testing.T) {
			f := newRebuildAdmissionFixture(t)
			if err := f.release(t, ""); err != nil {
				t.Fatal(err)
			}
			base := reservationTestBase.Add(4 * time.Minute)
			numbers := testLeaseNumbers{profile: 1, runtime: 1, helper: 1, namespace: 2, generation: 2}
			a := testRouteReservationAdmissionForNumbers(t, numbers, "4.2.2.1", "8.8.4.4", base)
			a.helper.Interface = LabRouteTrafficInterface
			trust := withRuntimeState(t, ReservationContext{Profile: a.profile, Binding: a.binding, Runtime: a.runtime,
				Helper: a.helper, Lab: a.lab})
			route := routeReservationFlowTransport{reservationFlowTransport{fixture: a, now: base}}
			var err error
			var calls []string
			if prepare {
				transport := &routePreparationFlowTransport{authority: f.authority, routeReservationFlowTransport: route}
				block(t, f.authority, trust)
				_, err = f.authority.reserveAndPrepareRebuiltRouteAt(t.Context(), transport, f.signer, trust, f.previous,
					true, transport.clock)
				calls = transport.calls
			} else {
				transport := rebuildFlowTransport{routeReservationFlowTransport: &route,
					beforeCandidate: func() { block(t, f.authority, trust) }}
				constraint := &routeRebuildConstraint{previous: f.previous, sameIP: true}
				_, err = reserveVerifiedEgressWithConstraintAt(t.Context(), f.journal, transport, f.signer, trust,
					constraint, transport.clock)
				calls = route.calls
			}
			check(t, err, calls, f.authority)
		})
	}
}
