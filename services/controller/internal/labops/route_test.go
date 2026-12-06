package labops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// The helper builds single-hop routes only: a double-hop profile is refused before any helper call.
// The fake transport has no CreateLab or ConnectTunnel, so reaching them would panic.
func TestRoutesTheHelperCannotBuild(t *testing.T) {
	session, transport, _ := stageSession(t)
	counter := &readCounter{stageTransport: transport}
	session.Provider = countingProvider{stageProvider{transport: transport}, counter}
	config := []byte("[Interface]\n")

	store, err := control.NewStore(filepath.Join(session.DataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	chain, err := store.CreateProfileWithRoute("Chain",
		control.RouteDefinition{Topology: control.TopologyDoubleHop, Transport: control.TransportDirect})
	if err != nil {
		t.Fatal(err)
	}

	for name, call := range map[string]func() error{
		"stage":        func() error { _, err := session.StageConfig(chain.ID, config); return err },
		"create lab":   func() error { _, err := session.CreateLab(chain.ID); return err },
		"recovery lab": func() error { _, err := session.CreateLabForRecovery(chain.ID); return err },
		"connect": func() error {
			_, err := session.ConnectTunnel(chain.ID, "egresslab-lab-0123456789abcdef", stageID)
			return err
		},
	} {
		if err := call(); labruntime.ErrorCode(err) != CodeRouteUnsupported {
			t.Errorf("%s: %v", name, err)
		}
	}

	if counter.reads != 0 || transport.calls != 0 {
		t.Fatalf("%d helper reads, %d calls", counter.reads, transport.calls)
	}

	state, err := control.LoadRuntimeState(session.DataDir)
	if err != nil {
		t.Fatal(err)
	}

	if _, bound := state.Binding(chain.ID); bound {
		t.Fatal("a refused profile was bound")
	}

	// A provider's multi-hop server is one config: staged like any single hop.
	provider, err := store.CreateProfileWithRoute("Provider", control.RouteDefinition{
		Topology: control.TopologySingleHop, Transport: control.TransportDirect, ProviderMultiHop: true})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := session.StageConfig(provider.ID, config); err != nil || transport.calls != 1 {
		t.Fatalf("provider multi-hop: %v (%d calls)", err, transport.calls)
	}
}

type readCounter struct {
	*stageTransport
	reads int
}

func (c *readCounter) HelperInfo(ctx context.Context) (control.LabHelperInfo, error) {
	c.reads++
	return c.stageTransport.HelperInfo(ctx)
}

type countingProvider struct {
	stageProvider
	transport *readCounter
}

func (p countingProvider) Transport() labruntime.HelperTransport { return p.transport }

// A route edited into state.json under a profile that already has a lab and an endpoint: nothing is
// served, probed or reserved for it and a recovery's preflight stops it, all before any helper call.
func TestHandEditedRouteIsNeverServed(t *testing.T) {
	session, transport, profileID := stageSession(t)
	counter := &readCounter{stageTransport: transport}
	session.Provider = countingProvider{stageProvider{transport: transport}, counter}

	root := t.TempDir()
	session.ReservationRoot = func() (string, error) { return root, nil }

	if _, err := session.InitReservations(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(session.DataDir, "state.json")

	store, err := control.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	endpoint, err := store.CreateEndpoint("Local", "socks5", profileID, 1080)
	if err != nil {
		t.Fatal(err)
	}

	const namespace = "egresslab-lab-0123456789abcdef"

	bindForStage(t, session.DataDir, control.RuntimeBinding{ProfileID: profileID, RuntimeID: stageRuntime,
		Namespace: namespace, HelperEpoch: stageHelper, UpdatedAt: time.Now().UTC()})

	served, err := ReadEndpointRoute(session.DataDir, endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	edited := strings.Replace(strings.Replace(string(data), `"version": 1`, `"version": 2`, 1), `"kill_switch_required": true,`,
		`"kill_switch_required": true, "route": {"topology": "double_hop", "transport": "direct"},`, 1)
	if !strings.Contains(edited, "double_hop") || !strings.Contains(edited, `"version": 2`) {
		t.Fatalf("edit did not apply:\n%s", edited)
	}

	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}

	for name, call := range map[string]func() error{
		"serve":       func() error { _, err := ReadEndpointRoute(session.DataDir, endpoint.ID); return err },
		"probe":       func() error { _, err := session.ProbeEgress(profileID, namespace); return err },
		"multi probe": func() error { _, err := session.ProbeEgressMulti(profileID, namespace); return err },
		"reserve":     func() error { _, err := session.ReserveEgress(profileID, namespace); return err },
	} {
		if err := call(); labruntime.ErrorCode(err) != CodeRouteUnsupported {
			t.Errorf("%s: %v", name, err)
		}
	}

	var stop *RecoveryStop
	if err := RequireServedEndpoint(session.DataDir, served); !errors.As(err, &stop) || !RecoveryTerminal(err) {
		t.Errorf("recovery preflight: %v", err)
	}

	// Refused inside an attempt, after its lab exists, the attempt's lab is dropped; the next
	// attempt's preflight then stops the recovery.
	if RecoveryTerminal(labruntime.Errorf(CodeRouteUnsupported, "x")) {
		t.Error("a rebuild refused for its route leaves its lab")
	}

	if counter.reads != 0 || transport.calls != 0 {
		t.Fatalf("%d helper reads, %d calls", counter.reads, transport.calls)
	}
}
