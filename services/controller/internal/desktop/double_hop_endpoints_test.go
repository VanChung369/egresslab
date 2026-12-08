package desktop

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func (r *listenRuntime) RouteProbeTarget(ctx context.Context, profileID, namespace string) (control.LabMultiProbeTarget, error) {
	return r.MultiProbeTarget(ctx, profileID, namespace)
}

func (r *listenRuntime) ProbeEgressRoute(ctx context.Context, profileID, namespace string, capability control.LabCapability) (control.LabRouteProbeInfo, error) {
	probe, err := r.ProbeEgressMulti(ctx, profileID, namespace, capability)
	if err != nil {
		return control.LabRouteProbeInfo{}, err
	}
	exit := control.LabRouteHopObservation{TunnelGeneration: probe.TunnelGeneration, IPv4: probe.IPv4,
		StartedAt: probe.StartedAt, FinishedAt: probe.FinishedAt, ObservedAt: probe.ObservedAt,
		HandshakeAt: probe.HandshakeAt, Sources: probe.Sources}
	entry := exit
	entry.IPv4 = netip.MustParseAddr("8.8.8.8")
	entry.Sources = append([]control.LabMultiProbeSourceInfo(nil), exit.Sources...)
	for i := range entry.Sources {
		entry.Sources[i].IPv4 = entry.IPv4
	}
	return control.LabRouteProbeInfo{ProfileID: profileID, Namespace: namespace, Topology: control.TopologyDoubleHop,
		TunnelGeneration: probe.TunnelGeneration, AttemptNonce: probe.AttemptNonce, ObservedAt: probe.ObservedAt,
		Entry: entry, Exit: exit}, nil
}

func (r *listenRuntime) ReserveRouteEgressCandidate(ctx context.Context, profileID, namespace string, capability control.LabCapability) (control.LabCandidateInfo, error) {
	return r.ReserveEgressCandidate(ctx, profileID, namespace, capability)
}

const testExitStage = "wgstage_ffffffffffffffffffffffffffffffff"

func (r *listenRuntime) RouteStageInfo(ctx context.Context, profileID, role string) (control.LabStageInfo, error) {
	if err := r.call(ctx, "RouteStageInfo "+role); err != nil {
		return control.LabStageInfo{}, err
	}
	id := testStage
	if role == control.RouteStageRoleExit {
		id = testExitStage
	}
	return control.LabStageInfo{ProfileID: profileID, StageID: id, Role: role, Compatible: true}, nil
}

func (r *listenRuntime) StageRouteConfig(context.Context, string, string, []byte, control.LabCapability) (control.LabStageInfo, error) {
	return control.LabStageInfo{}, fmt.Errorf("unexpected stage mutation")
}

func (r *listenRuntime) ConnectRoute(ctx context.Context, profileID, namespace, entry, exit string, capability control.LabCapability) (control.LabInfo, error) {
	if err := r.call(ctx, "ConnectRoute"); err != nil {
		return control.LabInfo{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	intent := capability.Claims.Intent
	if profileID != r.profileID || namespace != r.namespace || r.state != control.LabSealed ||
		entry != testStage || exit != testExitStage || intent.EntryStageID != entry || intent.ExitStageID != exit {
		return control.LabInfo{}, fmt.Errorf("unapproved route connect")
	}
	r.tunnels++
	r.generation, r.state = fmt.Sprintf("tunnelgen_%032x", r.tunnels), control.LabTunnelConfigured
	return control.LabInfo{ProfileID: profileID, Namespace: namespace, State: r.state, Topology: r.topology}, nil
}

func TestDoubleHopTrafficReadiness(t *testing.T) {
	f := monitoredRouteFixture(t)
	for _, tc := range []struct {
		name      string
		level     int
		healthy   bool
		want      string
		monitored bool
	}{
		{"older helper", control.LabRouteProbeInterface, true, RouteAttention, false},
		{"monitor only", control.LabRouteMonitorInterface, true, RouteAttention, true},
		{"provisioned", control.LabRouteTrafficInterface, true, RouteReady, false},
		{"expired", control.LabRouteTrafficInterface, false, RouteAttention, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.ops.helperAhead = tc.level - control.LabHelperInterface
			f.ops.leases[0].Healthy = tc.healthy
			snapshot := f.engine.Reconcile(t.Context())
			tunnel := snapshot.View().Tunnels[0]
			if tunnel.State != tc.want || tunnel.MonitorOnly != tc.monitored ||
				(tunnel.VerifiedTopology == control.TopologyDoubleHop) != (tc.want == RouteReady) {
				t.Fatalf("route observation: %+v", tunnel)
			}
			if routeState(&snapshot.Routes[0], false) != RouteUnknown {
				t.Fatal("unread journal reported readiness")
			}
		})
	}
	f.ops.leases[0].Healthy = true
	snapshot := f.engine.Reconcile(t.Context())
	for _, edit := range []func(*ProfileRoute){
		func(r *ProfileRoute) { r.Generation = "" },
		func(r *ProfileRoute) { r.holdEpoch = "" },
		func(r *ProfileRoute) { r.ObservedTopology = control.TopologySingleHop },
	} {
		r := snapshot.Routes[0]
		edit(&r)
		if routeState(&r, true) != RouteAttention {
			t.Fatalf("inconsistent route qualified for traffic: %+v", r)
		}
	}
}

func TestDoubleHopEndpointPreflightRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, *listenFixture)
		code   string
	}{
		{"automatic recovery on interface 5", func(t *testing.T, f *listenFixture) {
			t.Helper()
			policy := labops.DefaultRecoveryPolicy()
			policy.Enabled = true
			if err := f.engine.policies.set(f.profileID, policy, func(string) bool { return true }); err != nil {
				t.Fatal(err)
			}
			f.rt.update(func(r *listenRuntime) { r.info.Interface = control.LabRouteMonitorInterface })
		}, labruntime.CodeRuntimeUntrusted},
		{"helper restart", func(_ *testing.T, f *listenFixture) {
			f.rt.update(func(r *listenRuntime) { r.info.HelperID = "helper_ffffffffffffffffffffffffffffffff" })
		}, labruntime.CodeRuntimeUntrusted},
		{"wrong hold", func(_ *testing.T, f *listenFixture) {
			f.rt.update(func(r *listenRuntime) {
				r.leaseEdit = func(l *control.LabLeaseInfo) { l.ReservationID = "reservation_ffffffffffffffffffffffffffffffff" }
			})
		}, labruntime.CodeOwnershipMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newListenFixtureForTopology(t, true)
			tc.mutate(t, f)
			if err := f.start(); code(err) != tc.code || portListening(f.port) || f.engine.endpoints.active(f.endpointID) {
				t.Fatalf("start got %v, want %s before bind", err, tc.code)
			}
			if len(f.engine.endpoints.supervisors) != 0 {
				t.Fatal("started a Single-hop supervisor")
			}
			f.requireHold(t)
		})
	}
}

func createRouteTestEndpoint(t *testing.T, f *listenFixture, name, protocol, auth string) control.ProxyEndpoint {
	t.Helper()
	port := freeLoopbackPort(t)
	existing := f.store.Endpoints()
	for slices.ContainsFunc(existing, func(endpoint control.ProxyEndpoint) bool { return endpoint.Port == port }) {
		port = freeLoopbackPort(t)
	}
	request := fmt.Sprintf(`{"name":%q,"profile_id":%q,"protocol":%q,"port":%d,"authentication":%s}`,
		name, f.profileID, protocol, port, auth)
	handler := control.DesktopEndpointHandler(f.store, http.NotFoundHandler(), func(context.Context, string) (control.LabSigner, error) {
		return f.keys, nil
	})
	response := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/endpoints", strings.NewReader(request))
	r.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(response, r)
	var endpoint control.ProxyEndpoint
	if err := json.Unmarshal(response.Body.Bytes(), &endpoint); err != nil || response.Code != http.StatusCreated || endpoint.ID == "" {
		t.Fatalf("create %s: HTTP %d: %v", name, response.Code, err)
	}
	t.Cleanup(func() { _ = f.engine.endpoints.stopAll([]string{endpoint.ID}, 5*time.Second) })
	return endpoint
}

func TestDoubleHopMultipleEndpoints(t *testing.T) {
	n := newInternet(t)
	var address atomic.Value
	address.Store("8.8.4.4")
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, address.Load().(string))
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{n.ca.issue(t, "example.com", socksDestination.Addr())}}
	server.StartTLS()
	t.Cleanup(server.Close)
	f := newListenFixtureForTopology(t, true)
	n.site(socksDestination, server.Listener.Addr().String())
	n.answer("example.com", socksDestination.Addr().String())
	n.serve(t, f)
	f.engine.checkRoots = n.ca.pool
	connect := createRouteTestEndpoint(t, f, "Custom HTTP", control.ProxyProtocolHTTPConnect,
		`{"mode":"custom","username":"h3-test","password":"h3-test password"}`)
	open := createRouteTestEndpoint(t, f, "Loopback no auth", control.ProxyProtocolSOCKS5, `{"mode":"none"}`)
	ids := []string{f.endpointID, connect.ID, open.ID}
	for _, port := range []int{f.port, connect.Port, open.Port} {
		if portListening(port) {
			t.Fatal("a listener bound before Start")
		}
	}
	if err := f.engine.StartProfileEndpoints(t.Context(), f.profileID, f.step); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Admit(OperationRequest{Kind: OpDisconnect, ProfileID: f.profileID}); code(err) != CodeEndpointActive {
		t.Fatalf("disconnect while serving: %v", err)
	}
	if err := f.engine.RotateCredentials(t.Context(), connect.ID, f.step); code(err) != CodeEndpointActive {
		t.Fatalf("rotated a served endpoint: %v", err)
	}
	snapshot := f.engine.Reconcile(t.Context())
	for _, id := range ids {
		if item := f.itemOf(t, id, snapshot); item.State != EndpointReady || item.ReservationID != f.holdID {
			t.Fatalf("endpoint on shared hold: %+v", item)
		}
		if ip, err := f.engine.CheckConnection(t.Context(), id, "https://example.com/ip", f.step); err != nil || ip != "8.8.4.4" {
			t.Fatalf("check %s: %q %v", id, ip, err)
		}
	}
	if _, streams := f.rt.recorded(0); len(streams) != 2*len(ids) {
		t.Fatalf("want one DNS and one HTTPS stream per endpoint, got %d", len(streams))
	} else {
		for _, stream := range streams {
			intent := stream.Claims.Intent
			if intent.ReservationID != f.holdID || intent.TunnelGeneration != testGeneration {
				t.Fatal("stream used another hold or generation")
			}
		}
	}
	address.Store("8.8.8.8")
	if _, err := f.engine.CheckConnection(t.Context(), connect.ID, "https://example.com/ip", f.step); code(err) != CodeEgressMismatch {
		t.Fatalf("wrong Exit response passed: %v", err)
	}
	address.Store("8.8.4.4")
	client, err := socksConnect(loopbackAddr(f.port), f.credentials(t, f.endpointID), socksDestination)
	if err != nil || client.conn == nil {
		t.Fatalf("open a client before Stop: %+v %v", client, err)
	}
	defer client.conn.Close()
	if err := f.stop(); err != nil || portListening(f.port) {
		t.Fatalf("stop one listener: %v", err)
	}
	if err := client.conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	nread, err := client.conn.Read(make([]byte, 1))
	var netErr net.Error
	if nread != 0 || err == nil || (errors.As(err, &netErr) && netErr.Timeout()) {
		t.Fatalf("Stop did not close the client's stream: read %d, %v", nread, err)
	}
	if ip, err := f.engine.CheckConnection(t.Context(), connect.ID, "https://example.com/ip", f.step); err != nil || ip != "8.8.4.4" {
		t.Fatalf("stopping SOCKS5 affected HTTP CONNECT: %q %v", ip, err)
	}
	f.rt.fault()
	if got := f.itemOf(t, connect.ID, f.engine.Reconcile(t.Context())); got.State != EndpointDegraded {
		t.Fatalf("faulted route's listener: %+v", got)
	}
	if _, err := f.engine.CheckConnection(t.Context(), connect.ID, "https://example.com/ip", f.step); code(err) != CodeCheckFailed {
		t.Fatalf("a faulted route passed Check Connection: %v", err)
	}
	if err := f.engine.StopProfileEndpoints(t.Context(), f.profileID, f.step); err != nil {
		t.Fatal(err)
	}
	if portListening(connect.Port) || portListening(open.Port) {
		t.Fatal("Stop All left ports bound")
	}
	f.requireHold(t)
}

func TestDoubleHopEndpointStreamRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *listenFixture)
	}{
		{"binding removed", func(t *testing.T, f *listenFixture) {
			if _, err := control.UpdateRuntimeState(f.dataDir, func(state *control.RuntimeState) error {
				state.RemoveBinding(f.profileID)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{"topology changed", func(t *testing.T, f *listenFixture) {
			editState(t, f.engineFixture, func(state map[string]any) {
				delete(state["profiles"].([]any)[0].(map[string]any), "route")
			})
		}},
		{"helper restarted", func(_ *testing.T, f *listenFixture) {
			f.rt.update(func(r *listenRuntime) { r.info.HelperID = "helper_ffffffffffffffffffffffffffffffff" })
		}},
		{"interface downgraded", func(_ *testing.T, f *listenFixture) {
			f.rt.update(func(r *listenRuntime) { r.info.Interface = control.LabRouteMonitorInterface })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newListenFixtureForTopology(t, true)
			if err := f.start(); err != nil {
				t.Fatal(err)
			}
			credentials := f.credentials(t, f.endpointID)
			addr := net.JoinHostPort(control.EndpointListenHost, fmt.Sprint(f.port))
			echoThrough(t, addr, credentials, []byte("before route drift"))
			tc.change(t, f)
			answer, err := socksConnect(addr, credentials, socksDestination)
			if answer.conn != nil {
				answer.conn.Close()
			}
			if err != nil || answer.conn != nil || answer.reply == 0 {
				t.Fatalf("CONNECT after route changed: %+v %v", answer, err)
			}
			if _, streams := f.rt.recorded(0); len(streams) != 1 {
				t.Fatal("changed route reached the helper's stream admission")
			}
		})
	}
}
