//go:build linux

package helperipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

type routeProbeTestBackend func(context.Context, string, string) (MultiProbeObservation, MultiProbeObservation, error)

func (run routeProbeTestBackend) ProbeConfiguredRouteForGeneration(ctx context.Context, namespace, generation string) (
	MultiProbeObservation, MultiProbeObservation, error,
) {
	return run(ctx, namespace, generation)
}

func TestRouteProbeExplicitProvisioning(t *testing.T) {
	f, multi := newGenerationProbeFixture(t)
	backend := struct {
		*fakeGenerationProbeBackend
		routeProbeTestBackend
	}{fakeGenerationProbeBackend: multi}
	legacy, err := NewGenerationProbeLifecycleWithSlots(f.backend, backend, 2)
	if err != nil || legacy.routeProbeOperationEnabled() {
		t.Fatalf("adapter support enabled route probing automatically: %v", err)
	}
	enabled, err := NewRouteProbeLifecycleWithSlots(f.backend, backend, backend, 2)
	if err != nil || !enabled.routeProbeOperationEnabled() {
		t.Fatalf("explicit route probe provisioning failed: %v", err)
	}
}

func routeProbeAttemptObservations(template RouteProbeInfo, generation string, now time.Time) (
	MultiProbeObservation, MultiProbeObservation,
) {
	entry, exit := template.Entry, template.Exit
	for _, hop := range []*MultiProbeObservation{&entry, &exit} {
		hop.TunnelGeneration = generation
		hop.StartedAt, hop.ObservedAt, hop.FinishedAt = now, now, now
		hop.HandshakeAt = now.Add(-time.Second)
		hop.Sources = slices.Clone(hop.Sources)
		for i := range hop.Sources {
			hop.Sources[i].ObservedAt = now
		}
	}
	return entry, exit
}

func routeProbeRequest(t *testing.T, f *tunnelFixture, lab LabInfo, generation string) Request {
	t.Helper()
	intent, err := helperauth.NewRouteProbeIntent(lab.ProfileID, lab.Namespace, "9.9.9.9", generation)
	if err != nil {
		t.Fatal(err)
	}
	return f.mint(intent)
}

func TestRouteProbeLifecycle(t *testing.T) {
	for _, tt := range []struct {
		name        string
		wantErr     error
		wantWorker  bool
		wantCleanup bool
	}{
		{name: "success", wantWorker: true},
		{name: "disabled", wantErr: errLabUnavailable},
		{name: "stale generation", wantErr: errLabAuthorization},
		{name: "bad signature", wantErr: errLabAuthorization},
		{name: "same egress", wantErr: errLabFaulted, wantWorker: true, wantCleanup: true},
		{name: "backend failure", wantErr: errLabFaulted, wantWorker: true, wantCleanup: true},
		{name: "generation changed during probe", wantErr: errLabFaulted, wantWorker: true, wantCleanup: true},
		{name: "clock stepped", wantErr: errLabFaulted, wantWorker: true, wantCleanup: true},
		{name: "cancelled attempt", wantErr: errLabFaulted, wantWorker: true, wantCleanup: true},
		{name: "cleanup uncertain", wantErr: errLabUncertain, wantWorker: true, wantCleanup: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, backend, lab := configureRouteIPCFixture(t)
			template, _, _ := routeProbeEvidenceFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			valid := routeProbeRequest(t, f, lab, backend.generation)
			state := f.labs.tunnelStates.current()
			prior := &verifiedRouteEvidence{intent: *valid.Intent}
			state.verifiedRouteEvidence = prior
			calls := 0
			if tt.name == "cleanup uncertain" {
				backend.cleanupErr = errors.New("injected cleanup failure")
				state.candidateGeneration = backend.generation
			}
			if tt.name == "clock stepped" {
				f.labs.clockStable = func(time.Time, time.Time) bool { return false }
			}
			if tt.name != "disabled" {
				f.labs.routeProbes = routeProbeTestBackend(func(probeCtx context.Context, ns, generation string) (MultiProbeObservation, MultiProbeObservation, error) {
					calls++
					deadline, ok := probeCtx.Deadline()
					if !ok || time.Until(deadline) > verifiedProbeEvidenceTTL || ns != lab.Namespace || generation != backend.generation {
						t.Fatal("combined worker used the wrong identity or deadline")
					}
					if state.verifiedRouteEvidence != nil || state.verifiedEvidence != nil || state.localCandidate != nil ||
						f.labs.labs.peek(lab.ProfileID).State != LabFaulted {
						t.Fatal("accepted attempt kept an authorization or exposed a configured lab")
					}
					entry, exit := routeProbeAttemptObservations(template, generation, time.Now().UTC())
					switch tt.name {
					case "backend failure", "cleanup uncertain":
						return entry, exit, errors.New("injected probe failure")
					case "same egress":
						exit.IPv4 = entry.IPv4
						for i := range exit.Sources {
							exit.Sources[i].IPv4 = entry.IPv4
						}
					case "generation changed during probe":
						backend.generation = ipcGenerationB
					case "cancelled attempt":
						cancel()
					}
					return entry, exit, nil
				})
			}
			req := valid
			switch tt.name {
			case "stale generation":
				req = routeProbeRequest(t, f, lab, ipcGenerationB)
				valid = req
			case "bad signature":
				bad := *req.Capability
				bad.Signature = "invalid"
				req.Capability = &bad
			}
			info, err := f.labs.executeRouteProbe(ctx, req, f.verifier)
			if !errors.Is(err, tt.wantErr) || (calls == 1) != tt.wantWorker || (backend.cleanups == 1) != tt.wantCleanup {
				t.Fatalf("unexpected result: calls=%d cleanup=%d error=%v", calls, backend.cleanups, err)
			}
			if tt.wantErr == nil {
				if !validRouteProbeForCapability(&info, req.Intent, req.Capability) || state.verifiedRouteEvidence == nil ||
					!state.verifiedRouteEvidence.fresh(time.Now()) || state.verifiedEvidence != nil || state.localCandidate != nil || state.preparedLease != nil {
					t.Fatal("route probe published invalid evidence or authorization")
				}
				prior = state.verifiedRouteEvidence
				if _, err := f.labs.executeRouteProbe(ctx, req, f.verifier); !errors.Is(err, errLabAuthorization) ||
					calls != 1 || state.verifiedRouteEvidence != prior {
					t.Fatalf("replay changed the route or evidence: %v", err)
				}
				return
			}
			if info.AttemptNonce != "" || len(info.Entry.Sources) != 0 || len(info.Exit.Sources) != 0 {
				t.Fatal("failed probe returned evidence")
			}
			consumeErr := f.verifier.VerifyAndConsume(*valid.Capability, *valid.Intent)
			if !tt.wantWorker {
				if consumeErr != nil || state.verifiedRouteEvidence != prior || f.labs.labs.peek(lab.ProfileID) != lab {
					t.Fatalf("refusal before acceptance changed authorization state: %v", consumeErr)
				}
				return
			}
			if !errors.Is(consumeErr, helperauth.ErrCapabilityReplay) || state.verifiedRouteEvidence != nil ||
				f.labs.labs.peek(lab.ProfileID).State != LabFaulted {
				t.Fatalf("failed accepted attempt restored authorization or lost its fault: %v", consumeErr)
			}
			if tt.name == "cleanup uncertain" && (f.labs.tunnelStates.current() != state || state.candidateGeneration != ipcGenerationA) {
				t.Fatal("uncertain cleanup dropped the route or retirement binding")
			}
		})
	}
}

func serveRouteProbeFixture(t *testing.T, f *tunnelFixture) string {
	t.Helper()
	return serveWith(t, func(ctx context.Context, listener *net.UnixListener) error {
		return ServeWith(ctx, listener, uint32(os.Getuid()), ServerOptions{Labs: f.labs, Verifier: f.verifier})
	})
}

func TestRouteProbeIPC(t *testing.T) {
	requireUnprivileged(t)
	ctx := context.Background()
	for _, tt := range []struct{ name, wantCode string }{
		{name: "disabled", wantCode: CodeOperationDisabled},
		{name: "single hop", wantCode: CodeInvalidRequest},
		{name: "bad signature", wantCode: CodeAuthorizationDenied},
		{name: "stale generation", wantCode: CodeAuthorizationDenied},
		{name: "cleanup uncertain", wantCode: CodeStateUncertain},
		{name: "success"},
		{name: "restart"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var f *tunnelFixture
			var lab LabInfo
			generation := ipcGenerationA
			if tt.name == "single hop" {
				f, _ = newGenerationProbeFixture(t)
				lab = f.lab
			} else {
				f, _, lab = configureRouteIPCFixture(t)
			}
			if tt.name == "stale generation" {
				generation = ipcGenerationB
			}
			var calls atomic.Int32
			template, _, _ := routeProbeEvidenceFixture(t)
			if tt.name != "disabled" {
				f.labs.routeProbes = routeProbeTestBackend(func(_ context.Context, namespace, generation string) (MultiProbeObservation, MultiProbeObservation, error) {
					calls.Add(1)
					if namespace != lab.Namespace {
						return MultiProbeObservation{}, MultiProbeObservation{}, fmt.Errorf("unexpected namespace %q", namespace)
					}
					entry, exit := routeProbeAttemptObservations(template, generation, time.Now().UTC())
					if tt.name == "cleanup uncertain" {
						return entry, exit, errors.New("probe failed before cleanup")
					}
					return entry, exit, nil
				})
			}
			if tt.name == "cleanup uncertain" {
				f.tunnels.cleanupErr = errors.New("injected uncertain cleanup")
			}
			socket := serveRouteProbeFixture(t, f)
			req := routeProbeRequest(t, f, lab, generation)
			token := *req.Capability
			if tt.name == "bad signature" {
				token.Signature = "invalid"
			}
			response, err := ProbeEgressRoute(ctx, socket, lab.ProfileID, lab.Namespace, token)
			if tt.wantCode != "" {
				if ErrorCode(err) != tt.wantCode || response.RouteProbe != nil {
					t.Fatalf("unexpected route IPC refusal: %+v, %v", response, err)
				}
				if tt.name == "cleanup uncertain" {
					f.labs.mu.Lock()
					state := f.labs.tunnelStates.current()
					if calls.Load() != 1 || state == nil || state.verifiedRouteEvidence != nil {
						t.Error("uncertain cleanup published evidence or lost the tunnel")
					}
					f.labs.mu.Unlock()
				} else if calls.Load() != 0 || f.verifier.VerifyAndConsume(*req.Capability, *req.Intent) != nil {
					t.Fatal("route IPC refusal started the worker or consumed the nonce")
				}
				return
			}
			if err != nil || !response.OK || response.RouteProbe == nil || response.NetworkReady || calls.Load() != 1 {
				t.Fatalf("route IPC failed: %+v, %v", response, err)
			}
			if _, err := ProbeEgressRoute(ctx, socket, lab.ProfileID, lab.Namespace, token); ErrorCode(err) != CodeAuthorizationDenied || calls.Load() != 1 {
				t.Fatalf("route IPC replay was accepted: %v", err)
			}
			f.labs.mu.Lock()
			state := f.labs.tunnelStates.current()
			if state.verifiedRouteEvidence == nil || state.verifiedEvidence != nil || state.localCandidate != nil || state.preparedLease != nil {
				t.Error("success did not publish route evidence alone")
			}
			f.labs.mu.Unlock()
			if tt.name == "success" {
				if _, err := DisconnectTunnel(ctx, socket, lab.ProfileID, lab.Namespace); err != nil {
					t.Fatal(err)
				}
			} else if err := f.labs.Close(); err != nil {
				t.Fatal(err)
			}
			f.labs.mu.Lock()
			if state.verifiedRouteEvidence != nil {
				t.Error("disconnect or shutdown kept verified route evidence")
			}
			f.labs.mu.Unlock()
			if tt.name != "restart" {
				return
			}

			// A new lifecycle recreates the test lab under another helper epoch.
			restarted, _, newLab := configureRouteIPCFixture(t)
			if newLab != lab || restarted.labs.tunnelStates.current().verifiedRouteEvidence != nil {
				t.Fatal("fresh helper did not recreate the lab without evidence")
			}
			restarted.labs.routeProbes = routeProbeTestBackend(func(context.Context, string, string) (MultiProbeObservation, MultiProbeObservation, error) {
				calls.Add(1)
				return MultiProbeObservation{}, MultiProbeObservation{}, errors.New("stale helper epoch reached the worker")
			})
			newSocket := serveRouteProbeFixture(t, restarted)
			if _, err := ProbeEgressRoute(ctx, newSocket, lab.ProfileID, lab.Namespace, token); ErrorCode(err) != CodeAuthorizationDenied || calls.Load() != 1 {
				t.Fatalf("new helper accepted a prior epoch's capability: %v", err)
			}
		})
	}
}

func TestRouteProbeGenerationInvalidatesEvidence(t *testing.T) {
	f, backend, lab := configureRouteIPCFixture(t)
	state := f.labs.tunnelStates.current()
	state.candidateGeneration = ipcGenerationA
	state.verifiedRouteEvidence = &verifiedRouteEvidence{intent: *routeProbeRequest(t, f, lab, ipcGenerationA).Intent}
	backend.generation = ipcGenerationB
	f.labs.mu.Lock()
	defer f.labs.mu.Unlock()
	if generation, err := f.labs.currentGenerationLocked(context.Background(), lab); err != nil || generation != ipcGenerationB ||
		state.verifiedRouteEvidence != nil || state.candidateGeneration != ipcGenerationA || !state.candidateGenerationContradicted {
		t.Fatalf("generation change kept evidence or lost its retirement binding: %v", err)
	}
}

func TestRouteProbeIPCRejectsInvalidResponse(t *testing.T) {
	for _, tt := range []struct{ name, wantError string }{
		{name: "foreign operation", wantError: "invalid combined route probe response"},
		{name: "failed operation with evidence", wantError: "invalid combined route probe response"},
		{name: "network ready", wantError: "helper returned an invalid response"},
		{name: "wrong nonce", wantError: "invalid combined route probe response"},
		{name: "past attempt", wantError: "route evidence outside this request"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _, lab := configureRouteIPCFixture(t)
			template, _, _ := routeProbeEvidenceFixture(t)
			request := routeProbeRequest(t, f, lab, ipcGenerationA)
			socket := serveWith(t, func(_ context.Context, listener *net.UnixListener) error {
				defer listener.Close()
				conn, err := listener.AcceptUnix()
				if err != nil {
					return err
				}
				defer conn.Close()
				var incoming Request
				if err := ReadFrame(conn, &incoming); err != nil {
					return err
				}
				now := time.Now().UTC()
				if tt.name == "past attempt" {
					now = now.Add(-2 * time.Second)
				}
				evidence := template
				evidence.ProfileID, evidence.Namespace = lab.ProfileID, lab.Namespace
				evidence.AttemptNonce = request.Capability.Claims.Nonce
				evidence.Entry, evidence.Exit = routeProbeAttemptObservations(template, ipcGenerationA, now)
				evidence.ObservedAt = evidence.Entry.ObservedAt
				resp := Response{Version: Version, Operation: incoming.Operation, OK: true, RouteProbe: &evidence}
				switch tt.name {
				case "failed operation with evidence":
					resp.OK, resp.Code = false, CodeOperationDisabled
				case "network ready":
					resp.NetworkReady = true
				case "wrong nonce":
					evidence.AttemptNonce = strings.Repeat("f", 32)
				}
				return WriteFrame(conn, resp)
			})
			var err error
			if tt.name == "foreign operation" {
				_, err = Call(context.Background(), socket, OpPing)
			} else {
				_, err = ProbeEgressRoute(context.Background(), socket, lab.ProfileID, lab.Namespace, *request.Capability)
			}
			if err == nil || err.Error() != tt.wantError {
				t.Fatalf("unexpected response validation: %v", err)
			}
		})
	}
}
