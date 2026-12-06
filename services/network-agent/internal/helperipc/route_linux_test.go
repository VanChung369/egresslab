//go:build linux

package helperipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"testing"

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
	multi := &fakeMultiProbeTunnelBackend{fakeTunnelBackend: f.tunnels}
	probes := &fakeGenerationProbeBackend{fakeMultiProbeTunnelBackend: multi, generation: ipcGenerationA}
	backend := &routeIPCBackend{fakeGenerationProbeBackend: probes}
	f.labs.tunnels = backend
	f.labs.multiProbes = backend
	f.labs.generationProbes = backend
	f.labs.tunnelStates.maxSlots = slots
	return f, backend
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
