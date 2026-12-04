package desktop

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
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	testRuntime    = "runtime_00000000000000000000000000000001"
	testKey        = "1111111111111111111111111111111111111111111111111111111111111111"
	testHelper     = "helper_00000000000000000000000000000001"
	testNamespace  = "egresslab-lab-0000000000000001"
	testStage      = "wgstage_00000000000000000000000000000001"
	testHold       = "reservation_00000000000000000000000000000001"
	testAuthority  = "authority_00000000000000000000000000000001"
	testGeneration = "tunnelgen_00000000000000000000000000000001"
)

type fakeProvider struct{ kind, target string }

func (p fakeProvider) Name() string                          { return p.kind }
func (p fakeProvider) Kind() string                          { return p.kind }
func (p fakeProvider) Target() string                        { return p.target }
func (p fakeProvider) Detect(context.Context) error          { return nil }
func (p fakeProvider) Start(context.Context) error           { return nil }
func (p fakeProvider) Stop(context.Context) error            { return nil }
func (p fakeProvider) Transport() labruntime.HelperTransport { return nil }

func (p fakeProvider) Status(context.Context) (labruntime.Status, error) {
	return labruntime.Status{}, nil
}

func (p fakeProvider) Capabilities(context.Context) (labruntime.Capabilities, error) {
	return labruntime.Capabilities{}, nil
}

// fakeOps answers as a trusted helper with a journal; tests change what they need.
type fakeOps struct {
	calls []string

	holds   [][]control.EgressReservation // one answer per ListReservations; the last repeats
	labs    []control.LabInfo
	stage   control.LabStageInfo
	leases  []control.LabLeaseInfo // one answer per LeaseInfo; the last repeats
	release labops.ReleaseResult

	helperBehind int // levels the helper's interface is below the app's

	errs map[string][]error // per call, in order; nil once spent
}

func (f *fakeOps) call(name string) error {
	f.calls = append(f.calls, name)

	if errs := f.errs[name]; len(errs) > 0 {
		f.errs[name] = errs[1:]
		return errs[0]
	}

	return nil
}

func (f *fakeOps) HelperInfo() (control.LabHelperInfo, error) {
	return control.LabHelperInfo{}, f.call("HelperInfo")
}

func (f *fakeOps) TrustRuntime() (control.TrustedRuntime, error) {
	return control.TrustedRuntime{ID: testRuntime}, f.call("TrustRuntime")
}

func (f *fakeOps) CurrentRuntime(*control.RuntimeState) (control.TrustedRuntime, control.LabHelperInfo, error) {
	rt := control.TrustedRuntime{ID: testRuntime, PublicKeySHA256: testKey}
	info := control.LabHelperInfo{RuntimeID: testRuntime, HelperID: testHelper, PublicKeySHA256: testKey, AuthorizationConfigured: true,
		Interface: control.LabHelperInterface - f.helperBehind}
	return rt, info, f.call("CurrentRuntime")
}

func (f *fakeOps) ListLabs() ([]control.LabInfo, error) { return f.labs, f.call("ListLabs") }

func (f *fakeOps) StageInfo(string) (control.LabStageInfo, error) {
	return f.stage, f.call("StageInfo")
}

func (f *fakeOps) CreateLab(profileID string) (control.LabInfo, error) {
	return control.LabInfo{ProfileID: profileID, Namespace: testNamespace}, f.call("CreateLab")
}

func (f *fakeOps) ConnectTunnel(string, string, string) (control.LabInfo, error) {
	return control.LabInfo{}, f.call("ConnectTunnel")
}

func (f *fakeOps) ProbeEgressMulti(string, string) (control.LabMultiProbeInfo, error) {
	return control.LabMultiProbeInfo{}, f.call("ProbeEgressMulti")
}

func (f *fakeOps) ListReservations() (labops.ReservationListResult, error) {
	var holds []control.EgressReservation
	if len(f.holds) > 0 {
		holds = f.holds[0]
		if len(f.holds) > 1 {
			f.holds = f.holds[1:]
		}
	}

	return labops.ReservationListResult{Reservations: holds}, f.call("ListReservations")
}

func (f *fakeOps) ReserveEgress(profileID, namespace string) (labops.ReserveResult, error) {
	return labops.ReserveResult{AuthorityID: testAuthority, Reservation: control.EgressReservation{ID: testHold}}, f.call("ReserveEgress")
}

func (f *fakeOps) LeaseInfo(string, string) (control.LabLeaseInfo, error) {
	var lease control.LabLeaseInfo
	if len(f.leases) > 0 {
		lease = f.leases[0]
		if len(f.leases) > 1 {
			f.leases = f.leases[1:]
		}
	}

	return lease, f.call("LeaseInfo")
}

func (f *fakeOps) ReleaseEgress(string) (labops.ReleaseResult, error) {
	return f.release, f.call("ReleaseEgress")
}

func (f *fakeOps) DeleteLab(string, string) (control.LabInfo, error) {
	return control.LabInfo{}, f.call("DeleteLab")
}

func (f *fakeOps) count(name string) int {
	n := 0
	for _, c := range f.calls {
		if c == name {
			n++
		}
	}

	return n
}

type engineFixture struct {
	engine    *labEngine
	ops       *fakeOps
	dataDir   string
	root      string
	listening map[int]bool
	steps     []string
	profileID string
}

func (f *engineFixture) lease(healthy bool) control.LabLeaseInfo {
	return control.LabLeaseInfo{ProfileID: f.profileID, Namespace: testNamespace, Prepared: true,
		AuthorityID: testAuthority, ReservationID: testHold, Healthy: healthy}
}

func (f *engineFixture) hold(namespace string) control.EgressReservation {
	return control.EgressReservation{
		ID: testHold,
		Owner: control.LeaseOwner{ProfileID: f.profileID, RuntimeID: testRuntime, HelperEpoch: testHelper, Namespace: namespace,
			TunnelGeneration: testGeneration},
		IPv4:             netip.MustParseAddr("192.0.2.10"),
		PublicKeySHA256:  testKey,
		EvidenceNonce:    "evidence-nonce",
		ReservationNonce: "reservation-nonce",
		ReservedAt:       time.Unix(100, 0).UTC(),
	}
}

// newEngineFixture trusts one WSL runtime, binds the profile to it with a lab record when
// namespace is set, and stores one endpoint for it on port 1080.
func newEngineFixture(t *testing.T, namespace string) *engineFixture {
	t.Helper()

	f := &engineFixture{dataDir: t.TempDir(), root: t.TempDir(), listening: map[int]bool{}}

	store, err := control.NewStore(filepath.Join(f.dataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	profile, err := store.CreateProfile("Test")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.CreateEndpoint("Local", "socks5", profile.ID, 1080); err != nil {
		t.Fatal(err)
	}

	f.profileID = profile.ID

	if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
		if err := s.Trust(control.TrustedRuntime{ID: testRuntime, Provider: "wsl", Target: "Ubuntu-A",
			PublicKeySHA256: testKey, TrustedAt: time.Unix(1, 0)}); err != nil {
			return err
		}

		binding := control.RuntimeBinding{ProfileID: profile.ID, RuntimeID: testRuntime, UpdatedAt: time.Unix(1, 0)}
		if namespace != "" {
			binding.Namespace, binding.HelperEpoch = namespace, testHelper
		}

		return s.SetBinding(binding)
	}); err != nil {
		t.Fatal(err)
	}

	f.ops = &fakeOps{
		errs:  map[string][]error{},
		stage: control.LabStageInfo{StageID: testStage, Compatible: true},
	}

	f.engine = newLabEngine(f.dataDir, labops.Deps{Now: time.Now, ReservationRoot: func() (string, error) { return f.root, nil }})
	f.engine.open = func(context.Context, labruntime.RuntimeProvider) labOps { return f.ops }
	f.engine.newRuntime = func(kind string, opts labruntime.Options) (labruntime.RuntimeProvider, error) {
		return fakeProvider{kind: kind, target: opts.WSLDistro}, nil
	}
	f.engine.listening = func(port int) bool { return f.listening[port] }
	f.engine.probeGap, f.engine.busyGap, f.engine.healthGap = time.Millisecond, time.Millisecond, time.Millisecond
	f.engine.healthWait = 50 * time.Millisecond

	return f
}

func (f *engineFixture) step(name string, mutating bool) error {
	if mutating {
		name += "!"
	}
	f.steps = append(f.steps, name)
	return nil
}

func (f *engineFixture) connect(stageID string) (string, error) {
	return f.engine.Connect(context.Background(), f.profileID, testRuntime, stageID, f.step)
}

func (f *engineFixture) disconnect() error {
	return f.engine.Disconnect(context.Background(), f.profileID, f.step)
}

func code(err error) string {
	if err == nil {
		return ""
	}
	return labruntime.ErrorCode(err)
}

func TestConnectBuildsTheRouteInOrder(t *testing.T) {
	f := newEngineFixture(t, "")
	f.ops.leases = []control.LabLeaseInfo{f.lease(false), f.lease(true)}
	f.ops.errs["ProbeEgressMulti"] = []error{labruntime.Errorf(labruntime.CodeEvidenceUnavailable, "x")}
	f.ops.errs["ReserveEgress"] = []error{labruntime.Errorf(labops.CodeReservationBusy, "x")}

	stage, err := f.connect(testStage)
	if err != nil || stage != testStage {
		t.Fatalf("connect: %q %v", stage, err)
	}

	want := []string{"validate", "read_stage", "create_lab!", "connect_tunnel!", "verify_egress", "reserve_ip!",
		"confirm_lease", "confirm_health", "route_ready"}
	if !slices.Equal(f.steps, want) {
		t.Fatalf("steps %v", f.steps)
	}

	if f.ops.count("ProbeEgressMulti") != 2 || f.ops.count("ReserveEgress") != 2 || f.ops.count("LeaseInfo") != 2 {
		t.Fatalf("calls %v", f.ops.calls)
	}
}

func TestConnectUsesTheCurrentStageWhenNoneIsNamed(t *testing.T) {
	f := newEngineFixture(t, "")
	f.ops.leases = []control.LabLeaseInfo{f.lease(true)}

	if stage, err := f.connect(""); err != nil || stage != testStage {
		t.Fatalf("connect: %q %v", stage, err)
	}
}

func TestConnectRefusalsBeforeAnyChange(t *testing.T) {
	cases := map[string]func(f *engineFixture) string{
		"stage changed": func(f *engineFixture) string {
			f.ops.stage.StageID = "wgstage_00000000000000000000000000000002"
			return labruntime.CodeStageNotFound
		},
		"incompatible stage": func(f *engineFixture) string {
			f.ops.stage.Compatible = false
			return labruntime.CodeInvalidRequest
		},
		"profile already holds": func(f *engineFixture) string {
			f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}}
			return labops.CodeReservationHeld
		},
		"helper not trusted": func(f *engineFixture) string {
			f.ops.errs["CurrentRuntime"] = []error{labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "x")}
			return labruntime.CodeRuntimeUntrusted
		},
		"helper older than the app": func(f *engineFixture) string {
			f.ops.helperBehind = 1
			return CodeHelperIncompatible
		},
	}

	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newEngineFixture(t, "")
			want := setup(f)

			if _, err := f.connect(testStage); code(err) != want {
				t.Fatalf("connect: %v", err)
			}

			if f.ops.count("CreateLab") != 0 {
				t.Fatalf("calls %v", f.ops.calls)
			}
		})
	}
}

// A failed step leaves what exists: no release, no delete, whatever failed.
func TestConnectFailureCleansNothing(t *testing.T) {
	refusal := labruntime.Errorf(labruntime.CodeLabFaulted, "x")

	cases := map[string]func(f *engineFixture) string{
		"create": func(f *engineFixture) string {
			f.ops.errs["CreateLab"] = []error{refusal}
			return labruntime.CodeLabFaulted
		},
		"connect": func(f *engineFixture) string {
			f.ops.errs["ConnectTunnel"] = []error{refusal}
			return labruntime.CodeLabFaulted
		},
		"probe": func(f *engineFixture) string {
			f.ops.errs["ProbeEgressMulti"] = []error{refusal}
			return labruntime.CodeLabFaulted
		},
		"probe evidence spent": func(f *engineFixture) string {
			e := labruntime.Errorf(labruntime.CodeEvidenceUnavailable, "x")
			f.ops.errs["ProbeEgressMulti"] = []error{e, e, e, e}
			return labruntime.CodeEvidenceUnavailable
		},
		"reserve": func(f *engineFixture) string {
			f.ops.errs["ReserveEgress"] = []error{labruntime.Errorf(labops.CodeLeasePreparationUnconfirmed, "x")}
			return labops.CodeLeasePreparationUnconfirmed
		},
		"lease of another hold": func(f *engineFixture) string {
			lease := f.lease(true)
			lease.ReservationID = "reservation_00000000000000000000000000000002"
			f.ops.leases = []control.LabLeaseInfo{lease}
			return labops.CodeLeasePreparationUnconfirmed
		},
		"no fresh health": func(f *engineFixture) string {
			f.ops.leases = []control.LabLeaseInfo{f.lease(false)}
			return CodeMonitorUnhealthy
		},
	}

	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newEngineFixture(t, "")
			f.ops.leases = []control.LabLeaseInfo{f.lease(true)}
			want := setup(f)

			if _, err := f.connect(testStage); code(err) != want {
				t.Fatalf("connect: %v", err)
			}

			if f.ops.count("ReleaseEgress") != 0 || f.ops.count("DeleteLab") != 0 {
				t.Fatalf("calls %v", f.ops.calls)
			}
		})
	}

	f := newEngineFixture(t, "")
	f.ops.errs["ProbeEgressMulti"] = []error{refusal}
	_, _ = f.connect(testStage)

	if f.ops.count("ProbeEgressMulti") != 1 {
		t.Fatalf("only a missing answer is probed again: %v", f.ops.calls)
	}
}

func TestDisconnectReleasesThenDeletes(t *testing.T) {
	f := newEngineFixture(t, testNamespace)
	f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}, nil}
	f.ops.labs = []control.LabInfo{{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabTunnelConfigured}}
	f.ops.release.RevokedLease.GenerationRetired = true
	f.ops.errs["ReleaseEgress"] = []error{labruntime.Errorf(labops.CodeReservationBusy, "x")}

	if err := f.disconnect(); err != nil {
		t.Fatal(err)
	}

	want := []string{"ListReservations", "ReleaseEgress", "ReleaseEgress", "ListReservations", "CurrentRuntime", "ListLabs", "DeleteLab"}
	if !slices.Equal(f.ops.calls, want) {
		t.Fatalf("calls %v", f.ops.calls)
	}

	steps := []string{"check_listeners", "find_reservation", "release_reservation!", "confirm_retirement!",
		"recheck_reservation", "delete_lab!", "disconnected"}
	if !slices.Equal(f.steps, steps) {
		t.Fatalf("steps %v", f.steps)
	}
}

// After a failed or partial connect: only what exists is undone.
func TestDisconnectOnlyWhatExists(t *testing.T) {
	f := newEngineFixture(t, testNamespace)
	f.ops.labs = []control.LabInfo{{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabSealed}}

	if err := f.disconnect(); err != nil {
		t.Fatal(err)
	}

	if f.ops.count("ReleaseEgress") != 0 || f.ops.count("DeleteLab") != 1 {
		t.Fatalf("calls %v", f.ops.calls)
	}

	f = newEngineFixture(t, "")

	if err := f.disconnect(); err != nil {
		t.Fatal(err)
	}

	if f.ops.count("ReleaseEgress") != 0 || f.ops.count("DeleteLab") != 0 {
		t.Fatalf("calls %v", f.ops.calls)
	}
}

func TestDisconnectNeverDeletesWithoutAConfirmedRelease(t *testing.T) {
	cases := map[string]func(f *engineFixture) string{
		"release unconfirmed": func(f *engineFixture) string {
			f.ops.errs["ReleaseEgress"] = []error{labruntime.Errorf(labops.CodeReservationReleaseUnconfirmed, "x")}
			return labops.CodeReservationReleaseUnconfirmed
		},
		"runtime lost": func(f *engineFixture) string {
			f.ops.errs["ReleaseEgress"] = []error{labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "x")}
			return labruntime.CodeRuntimeUnavailable
		},
		"busy throughout": func(f *engineFixture) string {
			busy := labruntime.Errorf(labops.CodeReservationBusy, "x")
			f.ops.errs["ReleaseEgress"] = []error{busy, busy, busy, busy, busy, busy}
			return labops.CodeReservationBusy
		},
		"generation not retired": func(f *engineFixture) string {
			f.ops.release.RevokedLease.GenerationRetired = false
			return labops.CodeLeaseRevocationUnconfirmed
		},
		"hold reappears": func(f *engineFixture) string {
			f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}, {f.hold(testNamespace)}}
			return labops.CodeReservationHeld
		},
		"hold of another lab": func(f *engineFixture) string {
			f.ops.holds = [][]control.EgressReservation{{f.hold("egresslab-lab-0000000000000002")}}
			return labruntime.CodeOwnershipMismatch
		},
	}

	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newEngineFixture(t, testNamespace)
			f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}, nil}
			f.ops.labs = []control.LabInfo{{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabTunnelConfigured}}
			f.ops.release.RevokedLease.GenerationRetired = true
			want := setup(f)

			if err := f.disconnect(); code(err) != want {
				t.Fatalf("disconnect: %v", err)
			}

			if f.ops.count("DeleteLab") != 0 {
				t.Fatalf("calls %v", f.ops.calls)
			}
		})
	}
}

func TestDisconnectRefusesARunningListener(t *testing.T) {
	f := newEngineFixture(t, testNamespace)
	f.listening[1080] = true

	if err := f.disconnect(); code(err) != CodeEndpointActive {
		t.Fatalf("disconnect: %v", err)
	}

	if len(f.ops.calls) != 0 {
		t.Fatalf("calls %v", f.ops.calls)
	}
}

func TestDisconnectRefusesASupervisedProfile(t *testing.T) {
	f := newEngineFixture(t, testNamespace)

	supervisor, err := control.LockProfileRecovery(f.root, f.profileID)
	if err != nil {
		t.Fatal(err)
	}
	defer supervisor.Close()

	if err := f.disconnect(); code(err) != CodeEndpointActive {
		t.Fatalf("disconnect: %v", err)
	}

	if len(f.ops.calls) != 0 {
		t.Fatalf("calls %v", f.ops.calls)
	}
}

func TestDisconnectKeepsTheRecoveryLock(t *testing.T) {
	f := newEngineFixture(t, testNamespace)
	f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}, nil}
	f.ops.release.RevokedLease.GenerationRetired = true

	var locked error

	f.engine.open = func(context.Context, labruntime.RuntimeProvider) labOps {
		if len(f.ops.calls) == 1 {
			lock, err := control.LockProfileRecovery(f.root, f.profileID)
			if err == nil {
				lock.Close()
			}
			locked = err
		}
		return f.ops
	}

	if err := f.disconnect(); err != nil {
		t.Fatal(err)
	}

	if !errors.Is(locked, control.ErrProfileSupervised) {
		t.Fatalf("lock during the release: %v", locked)
	}
}

func TestAdmitTrustTargets(t *testing.T) {
	e := newLabEngine(t.TempDir(), labops.Deps{})

	for _, r := range []OperationRequest{
		{Kind: OpTrustRuntime, Provider: "lima", Target: "-x"},
		{Kind: OpTrustRuntime, Provider: "lima", Target: ""},
		{Kind: OpTrustRuntime, Provider: "lima", Target: "a b"},
		{Kind: OpTrustRuntime, Provider: "auto", Target: ""},
		{Kind: OpTrustRuntime, Provider: "remote", Target: ""},
	} {
		if _, err := e.Admit(r); code(err) != CodeInvalidRequest {
			t.Errorf("%+v: %v", r, err)
		}
	}

	if _, err := e.Admit(OperationRequest{Kind: OpTrustRuntime, Provider: "lima", Target: "egresslab"}); err != nil {
		t.Fatal(err)
	}
}

func TestAdmitReadsLocalState(t *testing.T) {
	f := newEngineFixture(t, "")

	if id, err := f.engine.Admit(OperationRequest{Kind: OpConnect, ProfileID: f.profileID, RuntimeID: testRuntime}); err != nil || id != testRuntime {
		t.Fatalf("connect: %q %v", id, err)
	}

	if _, err := f.engine.Admit(OperationRequest{Kind: OpConnect, ProfileID: testProfile, RuntimeID: testRuntime}); code(err) != CodeProfileNotFound {
		t.Fatalf("unknown profile: %v", err)
	}

	if _, err := f.engine.Admit(OperationRequest{Kind: OpConnect, ProfileID: f.profileID,
		RuntimeID: "runtime_00000000000000000000000000000002"}); code(err) != labruntime.CodeRuntimeUntrusted {
		t.Fatalf("untrusted runtime: %v", err)
	}

	if id, err := f.engine.Admit(OperationRequest{Kind: OpDisconnect, ProfileID: f.profileID}); err != nil || id != testRuntime {
		t.Fatalf("disconnect: %q %v", id, err)
	}

	if _, err := f.engine.Admit(OperationRequest{Kind: OpDisconnect, ProfileID: testProfile}); code(err) != CodeProfileNotBound {
		t.Fatalf("unbound: %v", err)
	}

	if len(f.ops.calls) != 0 {
		t.Fatalf("admission reached the runtime: %v", f.ops.calls)
	}
}

func TestTrustReadsTheHelperFirst(t *testing.T) {
	f := newEngineFixture(t, "")
	f.ops.errs["HelperInfo"] = []error{labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "x")}

	if _, err := f.engine.TrustRuntime(context.Background(), "wsl", "Ubuntu-B", f.step); code(err) != labruntime.CodeRuntimeUnavailable {
		t.Fatalf("trust: %v", err)
	}

	if f.ops.count("TrustRuntime") != 0 || strings.Join(f.steps, ",") != "read_helper" {
		t.Fatalf("calls %v, steps %v", f.ops.calls, f.steps)
	}
}

func TestReconcileReadsResources(t *testing.T) {
	f := newEngineFixture(t, testNamespace)
	f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}}
	f.ops.labs = []control.LabInfo{{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabTunnelConfigured}}

	f.ops.leases = []control.LabLeaseInfo{f.lease(true)}

	snapshot := f.engine.Reconcile(context.Background())

	tunnels := snapshot.Tunnels()
	if len(tunnels.Items) != 1 || tunnels.ObservedAt == nil || tunnels.Items[0] != (ManagedTunnel{ProfileID: f.profileID,
		RuntimeID: testRuntime, Namespace: testNamespace, LabState: control.LabTunnelConfigured, Generation: testGeneration,
		State: RouteReady}) {
		t.Fatalf("tunnels %+v", tunnels)
	}

	holds := snapshot.ReservedIPs()
	if len(holds.Items) != 1 || holds.ObservedAt == nil || holds.Items[0] != (ReservedIP{ID: testHold, ProfileID: f.profileID,
		RuntimeID: testRuntime, Namespace: testNamespace, Generation: testGeneration, EgressIPv4: "192.0.2.10",
		ReservedAt: time.Unix(100, 0).UTC()}) {
		t.Fatalf("reservations %+v", holds)
	}

	leases := snapshot.Leases()
	if len(leases.Items) != 1 || leases.Items[0] != (LeaseStatus{ProfileID: f.profileID, ReservationID: testHold, Prepared: true,
		MonitorHealthy: true}) {
		t.Fatalf("leases %+v", leases)
	}

	f.ops.leases = []control.LabLeaseInfo{f.lease(false)}
	if snapshot := f.engine.Reconcile(context.Background()); snapshot.Routes[0].State != RouteAttention {
		t.Fatalf("unhealthy: %+v", snapshot)
	}

	// A lease prepared for another hold is not this hold's.
	other := f.lease(true)
	other.ReservationID = "reservation_00000000000000000000000000000002"
	f.ops.leases = []control.LabLeaseInfo{other}
	if snapshot := f.engine.Reconcile(context.Background()); snapshot.Routes[0].State != RouteAttention ||
		snapshot.Leases().Items[0].Prepared || snapshot.Leases().Items[0].MonitorHealthy || snapshot.Routes[0].Generation != "" {
		t.Fatalf("another hold's lease: %+v", snapshot)
	}

	f.ops.errs["ListReservations"] = []error{labruntime.Errorf(labops.CodeReservationJournalCorrupt, "x")}
	if snapshot := f.engine.Reconcile(context.Background()); snapshot.Routes[0].State != RouteUnknown ||
		snapshot.Tunnels().ErrorCode != labops.CodeReservationJournalCorrupt || len(snapshot.ReservedIPs().Items) != 0 ||
		snapshot.ReservedIPs().ErrorCode != labops.CodeReservationJournalCorrupt {
		t.Fatalf("journal unreadable: %+v", snapshot)
	}

	// A lab whose hold names another namespace shows no generation, even with that hold's lease.
	f.ops.labs[0].Namespace = "egresslab-lab-0000000000000002"
	f.ops.leases = []control.LabLeaseInfo{f.lease(true)}
	if tunnel := f.engine.Reconcile(context.Background()).Tunnels().Items[0]; tunnel.Generation != "" || tunnel.State != RouteAttention {
		t.Fatalf("another lab: %+v", tunnel)
	}
	f.ops.labs[0].Namespace = testNamespace

	f.ops.labs, f.ops.holds = nil, [][]control.EgressReservation{nil}
	if snapshot := f.engine.Reconcile(context.Background()); snapshot.Routes[0].State != RouteDisconnected {
		t.Fatalf("nothing left: %+v", snapshot)
	}
}

// A helper older than the app is not asked for its labs or leases, by a reconcile or a refresh.
func TestReconcileStopsAtAnOldHelper(t *testing.T) {
	f := newEngineFixture(t, testNamespace)
	f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}, {f.hold(testNamespace)}}
	f.ops.labs = []control.LabInfo{{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabTunnelConfigured}}
	f.ops.leases = []control.LabLeaseInfo{f.lease(true), f.lease(true)}
	f.ops.helperBehind = 1

	last := f.engine.Reconcile(context.Background())
	refreshed := f.engine.Refresh(context.Background(), last, nil)

	if f.ops.count("ListLabs") != 0 || f.ops.count("LeaseInfo") != 0 {
		t.Fatalf("calls %v", f.ops.calls)
	}

	for _, snapshot := range []Snapshot{last, refreshed} {
		if len(snapshot.Routes) != 1 || snapshot.Routes[0].ErrorCode != CodeHelperIncompatible ||
			snapshot.Routes[0].State != RouteUnknown {
			t.Fatalf("routes %+v", snapshot.Routes)
		}
	}
}

func TestRefreshReadsOnlyTheHelpers(t *testing.T) {
	f := newEngineFixture(t, testNamespace)
	f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}, nil}
	f.ops.labs = []control.LabInfo{{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabTunnelConfigured}}
	f.ops.leases = []control.LabLeaseInfo{f.lease(true), f.lease(false)}

	if refreshed := f.engine.Refresh(context.Background(), Snapshot{}, nil); refreshed.ObservedAt != nil || len(f.ops.calls) != 0 {
		t.Fatalf("refreshed before any reconcile: %+v, calls %v", refreshed, f.ops.calls)
	}

	last := f.engine.Reconcile(context.Background())
	refreshed := f.engine.Refresh(context.Background(), last, nil)

	if f.ops.count("ListReservations") != 1 || f.ops.count("LeaseInfo") != 2 {
		t.Fatalf("calls %v", f.ops.calls)
	}

	if refreshed.ReconciledAt != last.ReconciledAt || len(refreshed.ReservedIPs().Items) != 1 ||
		refreshed.Leases().Items[0].MonitorHealthy || refreshed.Routes[0].State != RouteAttention {
		t.Fatalf("refreshed %+v", refreshed)
	}

	// A runtime the observer found down is not called.
	calls := len(f.ops.calls)
	down := f.engine.Refresh(context.Background(), last, map[string]string{testRuntime: labruntime.CodeRuntimeUnavailable})
	if len(f.ops.calls) != calls || down.Routes[0].State != RouteUnknown || down.Routes[0].ErrorCode != labruntime.CodeRuntimeUnavailable {
		t.Fatalf("down: %+v, calls %v", down.Routes, f.ops.calls[calls:])
	}
}

func TestRefreshRetriesAnUnreadableJournal(t *testing.T) {
	f := newEngineFixture(t, testNamespace)
	f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}}
	f.ops.labs = []control.LabInfo{{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabTunnelConfigured}}
	f.ops.leases = []control.LabLeaseInfo{f.lease(true)}
	f.ops.errs["ListReservations"] = []error{labruntime.Errorf(labops.CodeReservationBusy, "x")}

	last := f.engine.Reconcile(context.Background())
	if last.JournalErrorCode != labops.CodeReservationBusy || last.Routes[0].State != RouteUnknown {
		t.Fatalf("first read: %+v", last)
	}

	refreshed := f.engine.Refresh(context.Background(), last, nil)
	if f.ops.count("ListReservations") != 2 || refreshed.JournalErrorCode != "" || refreshed.Routes[0].State != RouteReady {
		t.Fatalf("refreshed %+v, calls %v", refreshed, f.ops.calls)
	}
}
