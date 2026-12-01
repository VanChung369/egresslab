package helperipc

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func requireNoProbe(t *testing.T, f *tunnelFixture) {
	t.Helper()

	f.labs.labs.mu.RLock()
	defer f.labs.labs.mu.RUnlock()

	if len(f.labs.labs.probing) != 0 {
		t.Fatal("a probe's transient state was left")
	}
}

func foreignReader(t *testing.T, f *tunnelFixture) func() {
	t.Helper()

	release, ok := f.labs.tryLockProfileOperationMode(tunnelTestProfile, profileOperationMetadata)
	if !ok {
		t.Fatal("foreign reader refused")
	}

	return release
}

// newGenerationProbeFixtureBeside is newGenerationProbeFixture with another profile's sealed lab,
// created before the tunnel.
func newGenerationProbeFixtureBeside(t *testing.T) (*tunnelFixture, *fakeGenerationProbeBackend, LabInfo) {
	t.Helper()

	f := newTunnelFixture(t)
	other := f.createLab(t, tunnelTestProfile)

	multi := &fakeMultiProbeTunnelBackend{fakeTunnelBackend: f.tunnels, pin: netip.MustParseAddr("9.9.9.9")}
	f.labs.tunnels = multi
	f.labs.multiProbes = multi

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	backend := &fakeGenerationProbeBackend{fakeMultiProbeTunnelBackend: multi, generation: ipcGenerationA}
	f.labs.tunnels = backend
	f.labs.multiProbes = backend
	f.labs.generationProbes = backend

	return f, backend, other
}

func TestSharedGenerationProbeBesideReader(t *testing.T) {
	f, backend := newGenerationProbeFixture(t)

	release := foreignReader(t, f)
	defer release()

	ctx := context.Background()
	checked := false

	backend.mutate = func(*MultiProbeObservation) {
		checked = true

		if _, err := f.labs.snapshot(); !errors.Is(err, errLabBusy) {
			t.Errorf("transient lab state exposed: %v", err)
		}

		if _, err := f.labs.readMultiProbePolicy(ctx, f.verifier, multiProbeTestRuntimeID); !errors.Is(err, errLabBusy) {
			t.Errorf("policy during the probe: %v", err)
		}

		if _, err := f.execute(existingLabRequest(OpVerifyLab, f.lab)); !errors.Is(err, errLabBusy) {
			t.Errorf("same-profile verify: %v", err)
		}

		create := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: "profile_00000000000000dd"})
		if _, err := f.execute(create); !errors.Is(err, errLabBusy) {
			t.Errorf("an exclusive create beside the probe: %v", err)
		}
	}

	req := f.mint(generationProbeIntent(t, f.lab, backend.pin.String(), backend.generation))

	info, err := f.labs.executeMultiProbe(ctx, req, f.verifier)
	if err != nil || !checked || info.TunnelGeneration != backend.generation {
		t.Fatalf("shared probe refused: %v", err)
	}

	if state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID); state.verifiedEvidence == nil {
		t.Fatal("verified evidence missing")
	}

	if labs, err := f.labs.snapshot(); err != nil || len(labs) != 1 || labs[0].State != LabTunnelConfigured {
		t.Fatalf("probe transition leaked: %v", err)
	}

	requireNoProbe(t, f)
}

func TestSharedProbeRefusesLateContainment(t *testing.T) {
	f, backend := newGenerationProbeFixture(t)
	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	release := foreignReader(t, f)

	backend.mutate = func(*MultiProbeObservation) { _ = f.labs.requestOwnershipContainmentLocked() }

	req := f.mint(generationProbeIntent(t, f.lab, backend.pin.String(), backend.generation))

	info, err := f.labs.executeMultiProbe(context.Background(), req, f.verifier)
	if !errors.Is(err, errLabUncertain) || info.IPv4.IsValid() || state.verifiedEvidence != nil {
		release()
		t.Fatalf("a probe survived containment: %v", err)
	}

	release()

	if backend.cleanups != 0 || f.labs.safety.hasPendingContainment() {
		t.Fatal("invalid containment finalization")
	}

	if lab, exists := f.labs.labs.get(f.lab.ProfileID); !exists || lab.State != LabFaulted {
		t.Fatal("a contained lab was restored")
	}

	requireNoProbe(t, f)
}

func TestSharedConfiguredVerifyBesideReader(t *testing.T) {
	f, backend := newGenerationProbeFixture(t)

	release := foreignReader(t, f)
	defer release()

	before := backend.verifies

	lab, err := f.execute(existingLabRequest(OpVerifyLab, f.lab))
	if err != nil || lab.State != LabTunnelConfigured || backend.verifies != before+1 {
		t.Fatalf("configured verify refused: %v", err)
	}
}

func TestSharedSingleSourceProbeBesideReader(t *testing.T) {
	f, backend := newProbeFixture(t)

	release := foreignReader(t, f)
	defer release()

	info, err := f.labs.executeProbe(context.Background(), f.mint(probeIntent(f.lab)), f.verifier)
	if err != nil || !info.IPv4.IsValid() || backend.probeCalls != 1 {
		t.Fatalf("single-source probe beside a reader: %v", err)
	}

	if lab, _ := f.labs.labs.get(f.lab.ProfileID); lab.State != LabTunnelConfigured {
		t.Fatal("the lab was not restored")
	}

	requireNoProbe(t, f)
}

func TestSharedMultiProbeV1BesideReader(t *testing.T) {
	f, backend := newMultiProbeFixture(t)

	release := foreignReader(t, f)
	defer release()

	info, err := f.labs.executeMultiProbe(context.Background(), f.mint(multiProbeIntent(f.lab, backend.pin.String())), f.verifier)
	if err != nil || !info.IPv4.IsValid() || backend.calls != 1 {
		t.Fatalf("multi-source probe beside a reader: %v", err)
	}

	if lab, _ := f.labs.labs.get(f.lab.ProfileID); lab.State != LabTunnelConfigured {
		t.Fatal("the lab was not restored")
	}

	requireNoProbe(t, f)
}

func TestSharedProbeOutcomes(t *testing.T) {
	for _, mode := range []string{"failure", "no answer", "containment in the unanswered read", "containment before consume",
		"shutdown"} {
		t.Run(mode, func(t *testing.T) {
			f, backend, other := newGenerationProbeFixtureBeside(t)
			state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)

			switch mode {
			case "failure":
				backend.probeErr = errors.New("probe failed")
			case "no answer":
				backend.probeErr = errTestSourceNoAnswer
			case "containment in the unanswered read":
				backend.probeErr = errTestSourceNoAnswer
				f.labs.generationProbes = &containingGenerationBackend{fakeGenerationProbeBackend: backend,
					contain: f.labs.safety.beginOwnershipContainment, skip: 1}
			case "containment before consume":
				f.labs.generationProbes = &containingGenerationBackend{fakeGenerationProbeBackend: backend,
					contain: f.labs.safety.beginOwnershipContainment}
			case "shutdown":
				backend.mutate = func(*MultiProbeObservation) { f.labs.safety.beginShutdown() }
			}

			req := f.mint(generationProbeIntent(t, f.lab, backend.pin.String(), backend.generation))
			_, err := f.labs.executeMultiProbe(context.Background(), req, f.verifier)

			lab, _ := f.labs.labs.get(f.lab.ProfileID)
			sealed, _ := f.labs.labs.get(other.ProfileID)

			switch mode {
			case "failure":
				if !errors.Is(err, errLabFaulted) || lab.State != LabFaulted || backend.cleanups != 1 || sealed.State != LabSealed {
					t.Fatalf("a failed probe faulted or cleaned up the wrong lab: %v", err)
				}
			case "no answer":
				if !errors.Is(err, errEvidenceUnavailable) || lab.State != LabTunnelConfigured || backend.cleanups != 0 {
					t.Fatalf("an unanswered probe was not restored: %v", err)
				}
			case "containment in the unanswered read":
				if !errors.Is(err, errLabUncertain) || lab.State != LabFaulted || backend.cleanups != 0 {
					t.Fatalf("a contained lab was restored: %v", err)
				}
			case "containment before consume":
				if !errors.Is(err, errLabUncertain) || backend.calls != 0 {
					t.Fatalf("a probe ran under containment: %v", err)
				}

				if err := f.verifier.VerifyAndConsume(*req.Capability, *req.Intent); err != nil {
					t.Fatalf("the refused probe consumed its capability: %v", err)
				}
			case "shutdown":
				if !errors.Is(err, errLabUnavailable) || backend.cleanups != 0 {
					t.Fatalf("a probe ended by shutdown: %v", err)
				}
			}

			if state.verifiedEvidence != nil {
				t.Fatal("evidence published")
			}

			requireNoProbe(t, f)
		})
	}
}

// A verification that meets a containment neither faults nor cleans up: its lab stays as it was until
// the finalization, which another profile's reader holds off here.
func TestSharedVerifyRefusesContainment(t *testing.T) {
	for _, mode := range []string{"configured", "sealed"} {
		t.Run(mode, func(t *testing.T) {
			f, backend, other := newGenerationProbeFixtureBeside(t)
			contain := func() { _ = f.labs.requestOwnershipContainmentLocked() }

			target := f.lab
			want := LabTunnelConfigured

			if mode == "configured" {
				backend.verifyErr = errors.New("kernel drift")
				f.labs.tunnels = &leaseCommitVerifyBackend{TunnelBackend: backend, beforeVerify: contain}
			} else {
				target, want = other, LabSealed
				f.labs.backend = &coordinationVerifyBackend{LabBackend: f.labs.backend,
					run: func(context.Context, string) error { contain(); return errors.New("firewall drift") }}
			}

			reader, ok := f.labs.tryLockProfileOperationMode("profile_00000000000000ee", profileOperationMetadata)
			if !ok {
				t.Fatal("foreign reader refused")
			}

			_, err := f.execute(existingLabRequest(OpVerifyLab, target))
			lab, _ := f.labs.labs.get(target.ProfileID)

			reader()

			if !errors.Is(err, errLabUncertain) || lab.State != want || backend.cleanups != 0 {
				t.Fatalf("a contained verification faulted or cleaned up: %s %v", lab.State, err)
			}
		})
	}
}

func TestSharedSingleSourceProbeInterrupted(t *testing.T) {
	for _, mode := range []string{"containment", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			f, backend := newProbeFixture(t)

			backend.during = func() {
				if mode == "containment" {
					_ = f.labs.requestOwnershipContainmentLocked()
				} else {
					f.labs.safety.beginShutdown()
				}
			}

			info, err := f.labs.executeProbe(context.Background(), f.mint(probeIntent(f.lab)), f.verifier)

			want := map[string]error{"containment": errLabUncertain, "shutdown": errLabUnavailable}[mode]
			if !errors.Is(err, want) || info.IPv4.IsValid() || backend.cleanups != 0 {
				t.Fatalf("a probe interrupted by %s: %v", mode, err)
			}

			if lab, _ := f.labs.labs.get(f.lab.ProfileID); lab.State != LabFaulted {
				t.Fatal("an interrupted probe restored its lab")
			}

			requireNoProbe(t, f)
		})
	}
}

// A creation block alone does not stop a verification, sealed or configured.
func TestSharedVerifyIgnoresBlock(t *testing.T) {
	f, backend, other := newGenerationProbeFixtureBeside(t)
	f.labs.safety.blockNewCreation()

	before := backend.verifies

	if lab, err := f.execute(existingLabRequest(OpVerifyLab, f.lab)); err != nil || lab.State != LabTunnelConfigured ||
		backend.verifies != before+1 {
		t.Fatalf("a configured verification stopped by a block: %v", err)
	}

	if lab, err := f.execute(existingLabRequest(OpVerifyLab, other)); err != nil || lab.State != LabSealed {
		t.Fatalf("a sealed verification stopped by a block: %v", err)
	}
}
