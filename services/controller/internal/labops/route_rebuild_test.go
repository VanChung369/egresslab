//go:build windows || linux || darwin

package labops

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	rebuildOldLab    = "egresslab-lab-1111111111111111"
	rebuildNewLab    = "egresslab-lab-2222222222222222"
	rebuildOldGen    = "tunnelgen_11111111111111111111111111111111"
	rebuildNewGen    = "tunnelgen_22222222222222222222222222222222"
	rebuildExitStage = "wgstage_22222222222222222222222222222222"
)

type routeRebuildTestProvider struct {
	stageProvider
	transport *routeRebuildTestTransport
}

func (p routeRebuildTestProvider) Transport() labruntime.HelperTransport { return p.transport }

type routeRebuildTestTransport struct {
	*stageTransport
	lab        control.LabInfo
	generation string
	probe      control.LabRouteProbeInfo
	candidate  control.LabCandidateInfo
	mode       string
	mutations  []string
	onDelete   func()
	onRevoke   func() // after the helper retired the generation, before its receipt is returned
	onLease    func()
	leaseWait  func(context.Context) error // after onLease; an error is the read's answer
	leaseErr   error
	lease      control.LabLeaseInfo
	duplicate  bool
	slow       time.Duration // each mutating call and the probe take this long
}

func (f *routeRebuildTestTransport) call(name string) {
	f.mutations = append(f.mutations, name)
	time.Sleep(f.slow)
}

func (f *routeRebuildTestTransport) ListLabs(context.Context) ([]control.LabInfo, error) {
	if f.duplicate {
		return []control.LabInfo{f.lab, f.lab}, nil
	}
	return []control.LabInfo{f.lab}, nil
}

func (f *routeRebuildTestTransport) LeaseInfo(ctx context.Context, _, _ string) (control.LabLeaseInfo, error) {
	f.mutations = append(f.mutations, "lease")
	if f.onLease != nil {
		f.onLease()
	}
	if f.leaseWait != nil {
		if err := f.leaseWait(ctx); err != nil {
			return control.LabLeaseInfo{}, err
		}
	}
	return f.lease, f.leaseErr
}

func (f *routeRebuildTestTransport) RouteStageInfo(_ context.Context, profileID, role string) (control.LabStageInfo, error) {
	id := stageID
	if role == control.RouteStageRoleExit {
		id = rebuildExitStage
		if f.mode == "changed stage" {
			id = "wgstage_ffffffffffffffffffffffffffffffff"
		}
	}
	return control.LabStageInfo{ProfileID: profileID, Role: role, StageID: id, Compatible: true}, nil
}

func (f *routeRebuildTestTransport) StageRouteConfig(context.Context, string, string, []byte, control.LabCapability) (control.LabStageInfo, error) {
	f.mutations = append(f.mutations, "stage")
	return control.LabStageInfo{}, errors.New("recovery attempted to replace an approved stage")
}

func (f *routeRebuildTestTransport) VerifyLab(_ context.Context, profileID, namespace string) (control.LabInfo, error) {
	if f.lab.ProfileID != profileID || f.lab.Namespace != namespace {
		return control.LabInfo{}, errors.New("verified a different lab")
	}
	return f.lab, nil
}

func (f *routeRebuildTestTransport) RevokeEgressLease(_ context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabRevokedLeaseInfo, error) {
	f.call("revoke")
	claims := capability.Claims
	if profileID != f.lab.ProfileID || namespace != rebuildOldLab || f.lab.State != control.LabFaulted ||
		claims.HelperID != f.info.HelperID || claims.Intent.TunnelGeneration != rebuildOldGen {
		return control.LabRevokedLeaseInfo{}, errors.New("revoked a different route")
	}
	if f.mode == "lost receipt" {
		return control.LabRevokedLeaseInfo{}, errors.New("lost retirement receipt")
	}
	if f.mode == "helper restarts after release" {
		f.info.HelperID = "helper_ffffffffffffffffffffffffffffffff"
	}
	if f.onRevoke != nil {
		f.onRevoke()
	}
	receipt := control.LabRevokedLeaseInfo{Intent: claims.Intent, HelperID: claims.HelperID, PublicKeySHA256: f.info.PublicKeySHA256,
		RevocationNonce: claims.Nonce, GenerationRetired: true}
	switch f.mode {
	case "not retired":
		receipt.GenerationRetired = false
	case "other generation":
		receipt.Intent.TunnelGeneration = rebuildNewGen
	case "other reservation":
		receipt.Intent.ReservationID = "reservation_" + strings.Repeat("f", 32)
	}
	return receipt, nil
}

func (f *routeRebuildTestTransport) DeleteLab(_ context.Context, profileID, namespace string) (control.LabInfo, error) {
	f.call("delete")
	if f.onDelete != nil {
		f.onDelete()
	}
	if profileID != f.lab.ProfileID || namespace != rebuildOldLab || f.mode == "delete failure" {
		return control.LabInfo{}, errors.New("delete outcome unavailable")
	}
	f.lab.State, f.lab.Topology = control.LabDeleted, ""
	return f.lab, nil
}

func (f *routeRebuildTestTransport) CreateLab(_ context.Context, profileID string, capability control.LabCapability) (control.LabInfo, error) {
	f.call("create")
	if f.lab.State != control.LabDeleted || capability.Claims.HelperID != f.info.HelperID ||
		capability.Claims.Intent != (control.LabIntent{Operation: "CreateLab", ProfileID: profileID}) {
		return control.LabInfo{}, errors.New("unexpected CreateLab")
	}
	f.lab = control.LabInfo{ProfileID: profileID, Namespace: rebuildNewLab, State: control.LabSealed}
	if f.mode == "reused namespace" {
		f.lab.Namespace = rebuildOldLab
	}
	if f.mode == "create uncertain" {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeStateUncertain, "created lab before response was lost")
	}
	return f.lab, nil
}

func (f *routeRebuildTestTransport) ConnectRoute(_ context.Context, profileID, namespace, entryID, exitID string,
	capability control.LabCapability,
) (control.LabInfo, error) {
	f.call("connect")
	expected := control.LabIntent{Operation: control.LabConnectRouteOp, ProfileID: profileID, Namespace: namespace,
		EntryStageID: stageID, ExitStageID: rebuildExitStage}
	if f.lab.Namespace != namespace || f.lab.State != control.LabSealed || entryID != stageID || exitID != rebuildExitStage ||
		capability.Claims.Intent != expected || capability.Claims.HelperID != f.info.HelperID {
		return control.LabInfo{}, errors.New("unexpected ConnectRoute")
	}
	if f.mode == "connect failure" {
		f.lab.Topology, f.lab.State = control.TopologyDoubleHop, control.LabFaulted
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeLabFaulted, "injected route connect failure")
	}
	f.lab.Topology, f.lab.State = control.TopologyDoubleHop, control.LabTunnelConfigured
	f.generation = rebuildNewGen
	if f.mode == "reused generation" {
		f.generation = rebuildOldGen
	}
	return f.lab, nil
}

func (f *routeRebuildTestTransport) RouteProbeTarget(_ context.Context, profileID, namespace string) (control.LabMultiProbeTarget, error) {
	f.mutations = append(f.mutations, "target")
	if f.lab.ProfileID != profileID || f.lab.Namespace != namespace || f.lab.State != control.LabTunnelConfigured {
		return control.LabMultiProbeTarget{}, errors.New("route target was not configured")
	}
	return f.target(), nil
}

func (f *routeRebuildTestTransport) target() control.LabMultiProbeTarget {
	return control.LabMultiProbeTarget{ProfileID: f.lab.ProfileID, Namespace: f.lab.Namespace, Topology: f.lab.Topology,
		TunnelGeneration: f.generation, LabMultiProbePolicy: control.LabMultiProbePolicy{
			Policy: control.LabRouteProbeOp, IdentIPv4: "9.9.9.9", HelperID: f.info.HelperID,
			RuntimeID: f.info.RuntimeID, PublicKeySHA256: f.info.PublicKeySHA256,
		}}
}

func (f *routeRebuildTestTransport) ProbeEgressRoute(_ context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabRouteProbeInfo, error) {
	f.call("probe")
	expected, err := control.NewLabRouteProbeIntent(profileID, namespace, "9.9.9.9", f.generation)
	if err != nil || capability.Claims.Intent != expected || capability.Claims.HelperID != f.info.HelperID {
		return control.LabRouteProbeInfo{}, errors.New("unexpected route probe capability")
	}
	now := time.Now().UTC()
	hop := func(address string) control.LabRouteHopObservation {
		ip := netip.MustParseAddr(address)
		return control.LabRouteHopObservation{TunnelGeneration: f.generation, IPv4: ip, StartedAt: now,
			FinishedAt: now, ObservedAt: now, HandshakeAt: now.Add(-time.Second),
			Sources: []control.LabMultiProbeSourceInfo{
				{Source: control.LabProbeSource, DestinationIPv4: netip.MustParseAddr(control.LabProbeIPv4), IPv4: ip, ObservedAt: now},
				{Source: control.LabMultiProbeIdentSource, DestinationIPv4: netip.MustParseAddr("9.9.9.9"), IPv4: ip, ObservedAt: now},
			}}
	}
	entry, exit := "8.8.8.8", "8.8.4.4"
	if f.generation == rebuildNewGen {
		entry = "4.2.2.1"
	}
	if f.mode == "changed exit" || f.mode == "different exit approved" {
		exit = "9.9.8.8"
	}
	f.probe = control.LabRouteProbeInfo{ProfileID: profileID, Namespace: namespace, Topology: control.TopologyDoubleHop,
		TunnelGeneration: f.generation, AttemptNonce: capability.Claims.Nonce, Entry: hop(entry), Exit: hop(exit), ObservedAt: now}
	return f.probe, nil
}

func (f *routeRebuildTestTransport) ReserveRouteEgressCandidate(_ context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabCandidateInfo, error) {
	f.mutations = append(f.mutations, "candidate")
	claims := capability.Claims
	expected, err := control.NewLabReserveRouteEgressCandidateIntent(profileID, namespace, "9.9.9.9", f.generation, f.probe.AttemptNonce)
	if err != nil || claims.Intent != expected || claims.HelperID != f.info.HelperID {
		return control.LabCandidateInfo{}, errors.New("unexpected route candidate capability")
	}
	f.candidate = control.LabCandidateInfo{LabMultiProbeTarget: f.target(), EvidenceNonce: f.probe.AttemptNonce,
		ReservationNonce: claims.Nonce, IPv4: f.probe.Exit.IPv4, ObservedAt: f.probe.ObservedAt,
		ExpiresAt: f.probe.ObservedAt.Add(59 * time.Second)}
	return f.candidate, nil
}

func (f *routeRebuildTestTransport) PrepareEgressLease(_ context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabPreparedLeaseInfo, error) {
	f.mutations = append(f.mutations, "prepare")
	claims := capability.Claims
	receipt := control.LabPreparedLeaseInfo{LabCandidateInfo: f.candidate, AuthorityID: claims.Intent.AuthorityID,
		ReservationID: claims.Intent.ReservationID, PreparationNonce: claims.Nonce}
	if profileID != f.lab.ProfileID || namespace != f.lab.Namespace || !receipt.MatchesCapability(capability) {
		return control.LabPreparedLeaseInfo{}, errors.New("unexpected route preparation capability")
	}
	if f.mode == "prepare refused" {
		return control.LabPreparedLeaseInfo{}, labruntime.Errorf(labruntime.CodeEvidenceUnavailable, "preparation response unavailable")
	}
	f.lease = control.LabLeaseInfo{ProfileID: profileID, Namespace: namespace, Topology: receipt.Topology,
		AuthorityID: receipt.AuthorityID, ReservationID: receipt.ReservationID, Prepared: true, Healthy: true}
	if f.mode == "wrong receipt" {
		receipt.ReservationID = "reservation_ffffffffffffffffffffffffffffffff"
	}
	return receipt, nil
}

func newConfiguredRouteSession(t *testing.T) (*Session, *routeRebuildTestTransport, control.RoutingProfile, control.RuntimeBinding) {
	t.Helper()
	s, stage, _ := stageSession(t)
	s.Ctx = t.Context()
	root := t.TempDir()
	s.ReservationRoot = func() (string, error) { return root, nil }
	store, err := control.NewStore(filepath.Join(s.DataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	profile, err := store.CreateProfileWithRoute("Route recovery", control.RouteDefinition{
		Topology: control.TopologyDoubleHop, Transport: control.TransportDirect,
	})
	if err != nil {
		t.Fatal(err)
	}
	stage.info.Interface = control.LabRouteProbeInterface
	f := &routeRebuildTestTransport{stageTransport: stage, generation: rebuildOldGen,
		lab: control.LabInfo{ProfileID: profile.ID, Namespace: rebuildOldLab, State: control.LabTunnelConfigured,
			Topology: control.TopologyDoubleHop}}
	s.Provider = routeRebuildTestProvider{stageProvider{transport: stage}, f}
	binding := control.RuntimeBinding{ProfileID: profile.ID, RuntimeID: f.info.RuntimeID, HelperEpoch: f.info.HelperID,
		Namespace: rebuildOldLab, UpdatedAt: time.Now().UTC()}
	bindForStage(t, s.DataDir, binding)
	if _, err := s.InitReservations(); err != nil {
		t.Fatal(err)
	}
	return s, f, profile, binding
}

func newRouteRebuildSession(t *testing.T) (*Session, *routeRebuildTestTransport, routeRebuildPlan, *control.ReservationAuthority) {
	t.Helper()
	s, f, profile, binding := newConfiguredRouteSession(t)
	authority, keys, err := s.OpenReservationAuthority()
	if err != nil {
		t.Fatal(err)
	}
	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
		t.Fatal(err)
	}
	hold, err := authority.ReserveVerifiedEgress(t.Context(), f, keys, control.ReservationContext{
		Profile: profile, Binding: binding, Runtime: rt, Helper: info, Lab: f.lab, RuntimeStateDir: s.DataDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.mutations, f.lab.State = nil, control.LabFaulted
	policy := DefaultRecoveryPolicy()
	policy.Enabled = true
	plan := routeRebuildPlan{authorityID: authority.Info().ID, reservationID: hold.ID, owner: hold.Owner,
		publicKeySHA256: hold.PublicKeySHA256, entryStageID: stageID, exitStageID: rebuildExitStage, policy: policy}
	return s, f, plan, authority
}

func TestReserveMonitoredRoute(t *testing.T) {
	for _, tt := range []struct {
		name          string
		level         int
		optIn         bool
		refusePrepare bool
		wantSteps     []string
		wantState     string
		wantError     string
		wantHolds     int
	}{
		{name: "without opt-in", level: control.LabRouteMonitorInterface, wantSteps: []string{"target", "probe", "candidate"},
			wantState: "reserved", wantHolds: 1},
		{name: "old helper", level: control.LabRouteProbeInterface, optIn: true, wantError: CodeRouteUnsupported},
		{name: "prepared", level: control.LabRouteMonitorInterface, optIn: true, wantSteps: []string{"target", "probe", "candidate", "prepare"},
			wantState: "prepared", wantHolds: 1},
		{name: "unconfirmed", level: control.LabRouteMonitorInterface, optIn: true, refusePrepare: true,
			wantSteps: []string{"target", "probe", "candidate", "prepare"}, wantError: CodeLeasePreparationUnconfirmed, wantHolds: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, f, profile, binding := newConfiguredRouteSession(t)
			f.info.Interface = tt.level
			if tt.refusePrepare {
				f.mode = "prepare refused"
			}
			reserve := s.ReserveProfileEgress
			if tt.optIn {
				reserve = s.ReserveMonitoredRouteEgress
			}
			result, err := reserve(profile.ID, binding.Namespace)
			if tt.wantError == "" && err != nil || tt.wantError != "" && labruntime.ErrorCode(err) != tt.wantError {
				t.Fatalf("reserve: %v, expected %q", err, tt.wantError)
			}
			listed, err := s.ListReservations()
			if err != nil || len(listed.Reservations) != tt.wantHolds || !slices.Equal(f.mutations, tt.wantSteps) {
				t.Fatalf("reservations %+v, helper steps %v, error %v", listed.Reservations, f.mutations, err)
			}
			if result.State != tt.wantState || result.ActivationAllowed || result.NetworkReady {
				t.Fatalf("unexpected reservation result: %+v", result)
			}
			if tt.wantState == "prepared" && (result.PreparedLease.Topology != control.TopologyDoubleHop ||
				result.PreparedLease.ReservationID != listed.Reservations[0].ID) {
				t.Fatalf("prepared lease did not match its hold: %+v", result)
			}
		})
	}
}

func TestRouteRebuildControlledAttempt(t *testing.T) {
	steps := []string{"revoke", "delete", "create", "connect", "target", "probe", "candidate"}
	for _, tt := range []struct {
		mode         string
		steps        int
		keepsOldHold bool
		exitIP       string
	}{
		{mode: "success", steps: len(steps), exitIP: "8.8.4.4"},
		{mode: "different exit approved", steps: len(steps), exitIP: "9.9.8.8"},
		{mode: "disabled", keepsOldHold: true},
		{mode: "changed helper", keepsOldHold: true},
		{mode: "changed runtime", keepsOldHold: true},
		{mode: "topology missing", keepsOldHold: true},
		{mode: "changed stage", keepsOldHold: true},
		{mode: "lost receipt", steps: 1, keepsOldHold: true},
		{mode: "not retired", steps: 1, keepsOldHold: true},
		{mode: "other generation", steps: 1, keepsOldHold: true},
		{mode: "other reservation", steps: 1, keepsOldHold: true},
		{mode: "release unconfirmed", steps: 1, keepsOldHold: true},
		{mode: "helper restarts after release", steps: 1},
		{mode: "delete failure", steps: 2},
		{mode: "create uncertain", steps: 3},
		{mode: "reused namespace", steps: 3},
		{mode: "connect failure", steps: 4},
		{mode: "reused generation", steps: 5},
		{mode: "changed exit", steps: 6},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			s, f, plan, authority := newRouteRebuildSession(t)
			f.mode = tt.mode
			switch tt.mode {
			case "disabled":
				plan.policy = DefaultRecoveryPolicy()
			case "changed helper":
				f.info.HelperID = "helper_ffffffffffffffffffffffffffffffff"
			case "changed runtime":
				f.info.RuntimeID = otherStageRuntime
			case "topology missing":
				f.lab.Topology = ""
			case "different exit approved":
				plan.policy.SameIP = false
			}
			f.onDelete = func() {
				unlock, err := s.LockBinding(t.Context(), plan.owner.ProfileID, time.Millisecond)
				if err == nil {
					unlock()
					t.Fatal("the binding lock was released before deletion")
				}
				if labruntime.ErrorCode(err) != labruntime.CodeLabBusy {
					t.Fatal(err)
				}
			}
			timings := DefaultRecoveryTimings()
			timings.BindingWait, timings.OpTimeout = time.Second, 3*time.Second
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.mode == "release unconfirmed" {
				f.onRevoke = cancel // the generation retired, then the durable release could not be confirmed
			}
			result, err := s.rebuildFaultedDoubleHopOnce(ctx, timings, plan)
			if (err == nil) != (tt.exitIP != "") || result.previousReleased == tt.keepsOldHold ||
				!slices.Equal(f.mutations, steps[:tt.steps]) {
				t.Fatalf("unexpected rebuild outcome: %+v %v, steps %v", result, err, f.mutations)
			}
			// A retirement the authority cannot confirm stops the loop, not just this attempt.
			var stop *RecoveryStop
			want := CodeLeaseRevocationUnconfirmed
			if tt.mode == "release unconfirmed" {
				want = CodeReservationReleaseUnconfirmed
			}
			if tt.steps == 1 && tt.keepsOldHold && (!errors.As(err, &stop) || labruntime.ErrorCode(err) != want) {
				t.Fatalf("an unconfirmed retirement did not stop the rebuild: %v", err)
			}
			holds, err := authority.List()
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tt.keepsOldHold:
				if len(holds) != 1 || holds[0].ID != plan.reservationID {
					t.Fatalf("preflight or unconfirmed retirement lost the old hold: %+v", holds)
				}
			case tt.exitIP != "":
				if len(holds) != 1 || holds[0].ID != result.hold.ID || holds[0].IPv4.String() != tt.exitIP ||
					result.lab.Namespace != rebuildNewLab || result.lab.Topology != control.TopologyDoubleHop ||
					result.hold.Owner.TunnelGeneration != rebuildNewGen ||
					result.hold.Owner.RuntimeID != plan.owner.RuntimeID || result.hold.Owner.HelperEpoch != plan.owner.HelperEpoch {
					t.Fatalf("incorrect rebuilt reservation: %+v, %+v", result, holds)
				}
			default:
				if len(holds) != 0 {
					t.Fatalf("a stopped rebuild created a hold: %+v", holds)
				}
				if tt.mode == "changed exit" && result.lab.Namespace != rebuildNewLab {
					t.Fatal("SameIP refusal lost the rebuilt lab identity")
				}
			}
		})
	}
}

func TestRouteRebuildPhasesHaveTheirOwnBounds(t *testing.T) {
	s, f, plan, _ := newRouteRebuildSession(t)
	f.slow = 150 * time.Millisecond
	timings := DefaultRecoveryTimings()
	timings.BindingWait, timings.OpTimeout = time.Second, 600*time.Millisecond
	result, err := s.rebuildFaultedDoubleHopOnce(t.Context(), timings, plan)
	if err != nil || result.hold.Owner.TunnelGeneration != rebuildNewGen {
		t.Fatalf("a rebuild whose phases each fit lost to their sum: %+v %v, steps %v", result, err, f.mutations)
	}
}

func TestRouteRebuildAttemptEndsAtItsLimit(t *testing.T) {
	s, f, plan, _ := newRouteRebuildSession(t)
	f.slow = 150 * time.Millisecond
	timings := DefaultRecoveryTimings()
	timings.BindingWait, timings.OpTimeout, timings.RouteAttemptLimit = time.Second, 600*time.Millisecond, 400*time.Millisecond
	started := time.Now()
	if _, err := s.rebuildFaultedDoubleHopOnce(t.Context(), timings, plan); err == nil || time.Since(started) > 2*time.Second {
		t.Fatalf("a rebuild past its attempt limit after %v: %v, steps %v", time.Since(started), err, f.mutations)
	}
}

func TestRouteRebuildMissingHold(t *testing.T) {
	s, f, plan, _ := newRouteRebuildSession(t)
	plan.reservationID = "reservation_ffffffffffffffffffffffffffffffff"
	timings := DefaultRecoveryTimings()
	timings.BindingWait = time.Second
	_, err := s.rebuildFaultedDoubleHopOnce(t.Context(), timings, plan)
	if labruntime.ErrorCode(err) != CodeReservationNotFound || len(f.mutations) != 0 {
		t.Fatalf("missing hold: %v, steps %v", err, f.mutations)
	}
}
