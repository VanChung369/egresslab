//go:build linux

package helperipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

type routeIPCBackend struct {
	*fakeGenerationProbeBackend
	entryID string
	exitID  string
}

func (b *routeIPCBackend) ConnectRouteStage(_ context.Context, _, _ string, entryID, exitID string) error {
	b.entryID, b.exitID = entryID, exitID
	return nil
}

func routeIPCFixture(t *testing.T, slots int) (*tunnelFixture, *routeIPCBackend) {
	t.Helper()
	f := newTunnelFixture(t)
	multi := &fakeMultiProbeTunnelBackend{fakeTunnelBackend: f.tunnels, pin: netip.MustParseAddr("9.9.9.9")}
	probes := &fakeGenerationProbeBackend{fakeMultiProbeTunnelBackend: multi, generation: ipcGenerationA}
	backend := &routeIPCBackend{fakeGenerationProbeBackend: probes}
	f.labs.tunnels = backend
	f.labs.multiProbes = backend
	f.labs.generationProbes = backend
	f.labs.tunnelStates.maxSlots = slots
	return f, backend
}

func configureRouteIPCFixture(t *testing.T) (*tunnelFixture, *routeIPCBackend, LabInfo) {
	t.Helper()
	f, backend := routeIPCFixture(t, 2)
	connect := helperauth.Intent{Operation: helperauth.OpConnectRoute, ProfileID: f.lab.ProfileID,
		Namespace: f.lab.Namespace, EntryStageID: tunnelTestStage, ExitStageID: "wgstage_ffffffffffffffffffffffffffffffff"}
	if _, err := f.execute(f.mint(connect)); err != nil {
		t.Fatal(err)
	}
	lab, exists := f.labs.labs.get(f.lab.ProfileID)
	if !exists || lab.Topology != LabDoubleHop || lab.State != LabTunnelConfigured {
		t.Fatalf("double-hop route not configured: %+v", lab)
	}
	return f, backend, lab
}

func TestRouteRefusesLegacyProbe(t *testing.T) {
	ctx := context.Background()
	f, backend, lab := configureRouteIPCFixture(t)
	before := backend.calls
	v2 := generationProbeIntent(t, lab, backend.pin.String(), backend.generation)
	req := f.mint(v2)
	if _, err := f.labs.executeMultiProbe(ctx, req, f.verifier); !errors.Is(err, errLabInvalid) || backend.calls != before {
		t.Fatalf("V2 reached the double-hop route: %v", err)
	}
	if err := f.verifier.VerifyAndConsume(*req.Capability, v2); err != nil {
		t.Fatalf("V2 refusal consumed its capability: %v", err)
	}

	// Exercise each legacy lifecycle policy with the same configured double-hop lab.
	f.labs.generationProbes = nil
	v1 := multiProbeIntent(lab, backend.pin.String())
	req = f.mint(v1)
	if _, err := f.labs.executeMultiProbe(ctx, req, f.verifier); !errors.Is(err, errLabInvalid) || backend.calls != before {
		t.Fatalf("V1 reached the double-hop route: %v", err)
	}
	if err := f.verifier.VerifyAndConsume(*req.Capability, v1); err != nil {
		t.Fatalf("V1 refusal consumed its capability: %v", err)
	}
	f.labs.multiProbes = nil
	probe := &fakeProbeTunnelBackend{fakeTunnelBackend: f.tunnels}
	f.labs.probes = probe
	single := probeIntent(lab)
	req = f.mint(single)
	if _, err := f.labs.executeProbe(ctx, req, f.verifier); !errors.Is(err, errLabInvalid) || probe.probeCalls != 0 {
		t.Fatalf("single-source probe reached the double-hop route: %v", err)
	}
	if err := f.verifier.VerifyAndConsume(*req.Capability, single); err != nil {
		t.Fatalf("single-source refusal consumed its capability: %v", err)
	}
	if after, exists := f.labs.labs.get(lab.ProfileID); !exists || after != lab {
		t.Fatal("refused probes changed lab state")
	}

	t.Run("single-hop V2 control", func(t *testing.T) {
		f, backend := newGenerationProbeFixture(t)
		intent := generationProbeIntent(t, f.lab, backend.pin.String(), backend.generation)
		if _, err := f.labs.executeMultiProbe(ctx, f.mint(intent), f.verifier); err != nil || backend.calls != 1 {
			t.Fatalf("single-hop V2 path failed: %v", err)
		}
	})
}

func TestRouteRefusesLegacyCandidate(t *testing.T) {
	f, backend, lab := configureRouteIPCFixture(t)
	// Emulate previously recorded V2 evidence. The topology guard must win even with fresh evidence.
	probe := f.mint(generationProbeIntent(t, lab, backend.pin.String(), backend.generation))
	now := time.Now()
	evidence := &verifiedMultiProbeEvidence{
		intent: *probe.Intent, helperID: probe.Capability.Claims.HelperID, nonce: probe.Capability.Claims.Nonce,
		ipv4: netip.MustParseAddr("8.8.4.4"), observedAt: now, recordedAt: now, expiresAt: now.Add(verifiedProbeEvidenceTTL),
	}
	state := f.labs.tunnelStates.current()
	state.verifiedEvidence = evidence
	intent, err := candidateIntentFromEvidence(evidence)
	if err != nil {
		t.Fatal(err)
	}
	req := f.mint(intent)
	before := backend.verifies
	if _, err := runCandidateRequest(f, req); !errors.Is(err, errLabInvalid) {
		t.Fatalf("legacy candidate accepted for double hop: %v", err)
	}
	if backend.verifies != before || state.verifiedEvidence != evidence || state.localCandidate != nil {
		t.Fatal("refused candidate reached the backend or changed evidence")
	}
	if err := f.verifier.VerifyAndConsume(*req.Capability, intent); err != nil {
		t.Fatalf("candidate refusal consumed its capability: %v", err)
	}

	t.Run("single-hop control", func(t *testing.T) {
		f, _, req := newVerifiedCandidateFixture(t)
		if candidate, err := runCandidateRequest(f, req); err != nil || !candidate.valid() {
			t.Fatalf("single-hop candidate failed: %v", err)
		}
	})
}

func TestRouteNamespaceCapacity(t *testing.T) {
	f, _ := routeIPCFixture(t, maxManagedLabs)
	var last LabInfo
	for i := 1; i < maxManagedLabs; i++ {
		last = f.createLab(t, fmt.Sprintf("profile_%016x", i))
	}
	intent := helperauth.Intent{
		Operation: helperauth.OpConnectRoute, ProfileID: f.lab.ProfileID, Namespace: f.lab.Namespace,
		EntryStageID: tunnelTestStage, ExitStageID: "wgstage_ffffffffffffffffffffffffffffffff",
	}
	req := f.mint(intent)
	if _, err := f.execute(req); !errors.Is(err, errLabLimit) {
		t.Fatalf("route admission without room for a hop namespace: %v", err)
	}
	deletion := helperauth.Intent{Operation: OpDeleteLab, ProfileID: last.ProfileID, Namespace: last.Namespace}
	if _, err := f.execute(Request{Version: Version, Operation: OpDeleteLab, Intent: &deletion}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.execute(req); err != nil {
		t.Fatalf("route after freeing namespace capacity: %v", err)
	}
}

func TestRouteStageAndConnectIPC(t *testing.T) {
	requireUnprivileged(t)
	ctx := context.Background()
	f, backend := routeIPCFixture(t, 2)

	const profile = "profile_aaaaaaaaaaaaaaaa"
	const exitID = "wgstage_ffffffffffffffffffffffffffffffff"
	var stageMu sync.Mutex
	staged := make(map[string]StageInfo)
	read := func(profileID, role string) (StageInfo, error) {
		stageMu.Lock()
		defer stageMu.Unlock()
		if stage, ok := staged[role]; ok && stage.ProfileID == profileID {
			return stage, nil
		}
		return StageInfo{}, ErrStageNotFound
	}
	socket := serveWith(t, func(ctx context.Context, listener *net.UnixListener) error {
		return ServeWith(ctx, listener, uint32(os.Getuid()), ServerOptions{
			Labs: f.labs, Verifier: f.verifier,
			ReadStage:      func(string) (StageInfo, error) { return StageInfo{}, ErrStageNotFound },
			StageConfig:    (&fakeStager{}).stage,
			ReadRouteStage: read,
			StageRouteConfig: func(profileID, role string, _ []byte) (StageInfo, error) {
				id := tunnelTestStage
				if role == helperauth.StageRoleExit {
					id = exitID
				}
				stage := StageInfo{ProfileID: profileID, StageID: id, Compatible: true, Role: role}
				stageMu.Lock()
				staged[role] = stage
				stageMu.Unlock()
				return stage, nil
			},
		})
	})
	config := []byte("fixture")
	for _, role := range []string{helperauth.StageRoleEntry, helperauth.StageRoleExit} {
		stageIntent := helperauth.Intent{
			Operation: helperauth.OpStageRouteWireGuard, ProfileID: profile, StageRole: role, ConfigSHA256: ConfigSHA256(config),
		}
		resp, err := StageRouteWireGuardConfig(ctx, socket, profile, role, config, *f.mint(stageIntent).Capability)
		if err != nil || resp.Stage == nil || resp.Stage.Role != role {
			t.Fatalf("stage %s: %+v %v", role, resp, err)
		}
		readback, err := ReadRouteStageInfo(ctx, socket, profile, role)
		if err != nil || readback.Stage == nil || *readback.Stage != *resp.Stage {
			t.Fatalf("read %s stage: %+v %v", role, readback, err)
		}
	}

	create := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: profile})
	created, err := CreateSealedLab(ctx, socket, profile, *create.Capability)
	if err != nil {
		t.Fatal(err)
	}
	intent := helperauth.Intent{
		Operation: helperauth.OpConnectRoute, ProfileID: profile, Namespace: created.Lab.Namespace,
		EntryStageID: tunnelTestStage, ExitStageID: exitID,
	}
	capability := *f.mint(intent).Capability
	if _, err := ConnectRoute(ctx, socket, profile, intent.Namespace, exitID, tunnelTestStage, capability); ErrorCode(err) != CodeAuthorizationDenied {
		t.Fatalf("connect with swapped stages: %v", err)
	}
	connected, err := ConnectRoute(ctx, socket, profile, intent.Namespace, tunnelTestStage, exitID, capability)
	if err != nil || connected.Lab == nil || connected.Lab.Topology != LabDoubleHop {
		t.Fatalf("route connect: %+v %v", connected, err)
	}
	fallback := f.connectRequest()
	if _, err := ConnectTunnel(ctx, socket, f.lab.ProfileID, f.lab.Namespace, tunnelTestStage, *fallback.Capability); ErrorCode(err) != CodeLabBusy {
		t.Fatalf("another tunnel while the route holds both slots: %v", err)
	}
	f.labs.mu.Lock()
	f.tunnels.cleanupErr = errors.New("cleanup uncertain")
	f.labs.mu.Unlock()
	if _, err := DisconnectTunnel(ctx, socket, profile, intent.Namespace); ErrorCode(err) != CodeStateUncertain {
		t.Fatalf("uncertain route cleanup: %v", err)
	}
	if _, err := ConnectTunnel(ctx, socket, f.lab.ProfileID, f.lab.Namespace, tunnelTestStage, *fallback.Capability); ErrorCode(err) != CodeLabBusy {
		t.Fatalf("capacity released before cleanup: %v", err)
	}
	f.labs.mu.Lock()
	f.tunnels.cleanupErr = nil
	f.labs.mu.Unlock()
	if _, err := DisconnectTunnel(ctx, socket, profile, intent.Namespace); err != nil {
		t.Fatal(err)
	}
	if _, err := ConnectTunnel(ctx, socket, f.lab.ProfileID, f.lab.Namespace, tunnelTestStage, *fallback.Capability); err != nil {
		t.Fatalf("reusing refused capability after route cleanup: %v", err)
	}
	f.labs.mu.RLock()
	defer f.labs.mu.RUnlock()
	if backend.entryID != tunnelTestStage || backend.exitID != exitID {
		t.Fatalf("incorrect stage pair: %s %s", backend.entryID, backend.exitID)
	}
}
