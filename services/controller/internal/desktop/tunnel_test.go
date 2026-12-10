package desktop

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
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

type fakeOps struct {
	calls []string

	holds   [][]control.EgressReservation // one answer per ListReservations; the last repeats
	labs    []control.LabInfo
	stage   control.LabStageInfo
	leases  []control.LabLeaseInfo // one answer per LeaseInfo; the last repeats
	release labops.ReleaseResult

	helperBehind int    // levels the helper's interface is below the app's
	helperAhead  int    // levels above it
	staged       []byte // the config StageConfig was given
	stagedRole   string
	reached      string // the runtime CurrentRuntime finds, when not testRuntime
	helperID     string // when not testHelper
	helperKey    string // when not testKey
	authority    string // the journal's, when not testAuthority

	untrusted string

	errs map[string][]error // per call, in order; nil once spent

	leaseFor func(profileID string) (control.LabLeaseInfo, error) // when set, answers LeaseInfo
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

func or(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func (f *fakeOps) CurrentRuntime(*control.RuntimeState) (control.TrustedRuntime, control.LabHelperInfo, error) {
	rt := control.TrustedRuntime{ID: or(f.reached, testRuntime), PublicKeySHA256: testKey}
	info := control.LabHelperInfo{RuntimeID: rt.ID, HelperID: or(f.helperID, testHelper), PublicKeySHA256: or(f.helperKey, testKey),
		AuthorizationConfigured: true, Interface: control.LabHelperInterface - f.helperBehind + f.helperAhead}
	return rt, info, f.call("CurrentRuntime")
}

func (f *fakeOps) ListLabs() ([]control.LabInfo, error) { return f.labs, f.call("ListLabs") }

func (f *fakeOps) StageInfo(string) (control.LabStageInfo, error) {
	return f.stage, f.call("StageInfo")
}

func (f *fakeOps) StageConfig(profileID string, config []byte) (control.LabStageInfo, error) {
	f.staged = bytes.Clone(config)
	return control.LabStageInfo{ProfileID: profileID, StageID: testStage, Compatible: true}, f.call("StageConfig")
}

func (f *fakeOps) StageRouteConfig(profileID, role string, config []byte) (control.LabStageInfo, error) {
	f.staged, f.stagedRole = bytes.Clone(config), role
	return control.LabStageInfo{ProfileID: profileID, StageID: testStage, Compatible: true, Role: role}, f.call("StageRouteConfig")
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

	return labops.ReservationListResult{Authority: control.ReservationAuthorityInfo{ID: or(f.authority, testAuthority)},
		Reservations: holds}, f.call("ListReservations")
}

func (f *fakeOps) ReserveEgress(profileID, namespace string) (labops.ReserveResult, error) {
	return labops.ReserveResult{AuthorityID: testAuthority, Reservation: control.EgressReservation{ID: testHold}}, f.call("ReserveEgress")
}

func (f *fakeOps) LeaseInfo(profileID, _ string) (control.LabLeaseInfo, error) {
	if f.leaseFor != nil {
		f.calls = append(f.calls, "LeaseInfo")
		return f.leaseFor(profileID)
	}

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

// DeleteLabWithoutHold reads the holds as the real one does under the binding lock, then deletes.
func (f *fakeOps) DeleteLabWithoutHold(profileID, _ string) (control.LabInfo, error) {
	holds, err := f.ListReservations()
	if err != nil {
		return control.LabInfo{}, err
	}

	for _, hold := range holds.Reservations {
		if hold.Owner.ProfileID == profileID {
			return control.LabInfo{}, labruntime.Errorf(labops.CodeReservationHeld, "profile still holds an address")
		}
	}

	return control.LabInfo{}, f.call("DeleteLab")
}

func (f *fakeOps) UnbindProfile(string) (*control.RuntimeState, error) {
	return nil, f.call("UnbindProfile")
}

func (f *fakeOps) UntrustUnusedRuntime(runtimeID string) (*control.RuntimeState, error) {
	f.untrusted = runtimeID
	return nil, f.call("UntrustUnusedRuntime")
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
	store     *control.Store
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

	f := &engineFixture{dataDir: t.TempDir(), root: t.TempDir()}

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

	f.store = store
	f.engine = newLabEngine(f.dataDir, labops.Deps{Now: time.Now, ReservationRoot: func() (string, error) { return f.root, nil }}, store)
	f.engine.open = func(context.Context, labruntime.RuntimeProvider) labOps { return f.ops }
	f.engine.newRuntime = func(kind string, opts labruntime.Options) (labruntime.RuntimeProvider, error) {
		return fakeProvider{kind: kind, target: opts.WSLDistro}, nil
	}
	f.engine.probeGap, f.engine.busyGap, f.engine.healthGap = time.Millisecond, time.Millisecond, time.Millisecond
	f.engine.labBusyGap = time.Millisecond
	f.engine.healthWait = 50 * time.Millisecond

	return f
}

func (f *engineFixture) rebind(namespace, helper string) {
	if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
		return s.SetBinding(control.RuntimeBinding{ProfileID: f.profileID, RuntimeID: testRuntime, Namespace: namespace,
			HelperEpoch: helper, UpdatedAt: time.Unix(2, 0)})
	}); err != nil {
		panic(err)
	}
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
	f.ops.errs["CreateLab"] = []error{labruntime.Errorf(labruntime.CodeLabBusy, "x")}
	f.ops.errs["ConnectTunnel"] = []error{labruntime.Errorf(labruntime.CodeLabBusy, "x")}

	stage, err := f.connect(testStage)
	if err != nil || stage != testStage {
		t.Fatalf("connect: %q %v", stage, err)
	}

	want := []string{"validate", "read_stage", "create_lab!", "connect_tunnel!", "verify_egress!", "reserve_ip!",
		"confirm_lease", "confirm_health", "route_ready"}
	if !slices.Equal(f.steps, want) {
		t.Fatalf("steps %v", f.steps)
	}

	if f.ops.count("CreateLab") != 2 || f.ops.count("ConnectTunnel") != 2 || f.ops.count("ProbeEgressMulti") != 2 ||
		f.ops.count("ReserveEgress") != 2 || f.ops.count("LeaseInfo") != 2 {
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

func TestReconnectKeepsTheExistingRouteWhenTheStageIsMissing(t *testing.T) {
	f := newEngineFixture(t, testNamespace)
	f.ops.errs["StageInfo"] = []error{labruntime.Errorf(labruntime.CodeStageNotFound, "missing stage")}

	_, err := f.engine.Reconnect(context.Background(), f.profileID, testRuntime, f.step)
	if code(err) != labruntime.CodeStageNotFound {
		t.Fatalf("reconnect: %v", err)
	}
	if !slices.Equal(f.steps, []string{"read_stage"}) || !slices.Equal(f.ops.calls, []string{"StageInfo"}) {
		t.Fatalf("reconnect touched the existing route: steps %v; helper calls %v", f.steps, f.ops.calls)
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
		"lab busy past the wait": func(f *engineFixture) string {
			f.engine.labBusyWait = 20 * time.Millisecond
			f.ops.errs["CreateLab"] = slices.Repeat([]error{labruntime.Errorf(labruntime.CodeLabBusy, "x")}, 10_000)
			return labruntime.CodeLabBusy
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
	f.ops.errs["DeleteLab"] = []error{labruntime.Errorf(labruntime.CodeLabBusy, "x")}

	if err := f.disconnect(); err != nil {
		t.Fatal(err)
	}

	want := []string{"ListReservations", "ReleaseEgress", "ReleaseEgress", "ListReservations", "CurrentRuntime", "ListLabs",
		"ListReservations", "DeleteLab", "ListReservations", "DeleteLab"}
	if !slices.Equal(f.ops.calls, want) {
		t.Fatalf("calls %v", f.ops.calls)
	}

	steps := []string{"check_listeners", "find_reservation", "release_reservation!", "confirm_retirement!",
		"recheck_reservation", "delete_lab!", "disconnected"}
	if !slices.Equal(f.steps, steps) {
		t.Fatalf("steps %v", f.steps)
	}
}

func TestDisconnectLeavesALabWhoseHoldAppearsBetweenDeletes(t *testing.T) {
	f := newEngineFixture(t, testNamespace)
	f.ops.holds = [][]control.EgressReservation{nil, nil, nil, {f.hold(testNamespace)}}
	f.ops.labs = []control.LabInfo{{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabSealed}}
	f.ops.errs["DeleteLab"] = []error{labruntime.Errorf(labruntime.CodeLabBusy, "x")}

	if err := f.disconnect(); code(err) != labops.CodeReservationHeld {
		t.Fatalf("disconnect: %v", err)
	}

	if f.ops.count("DeleteLab") != 1 {
		t.Fatalf("calls %v", f.ops.calls)
	}
}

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
	f.holdServing(t)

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

// A lab CLI serve-endpoint -recover of the profile may rebuild its route at any moment: a connect or
// an import beside it is refused before anything is read.
func TestConnectAndImportRefuseASupervisedProfile(t *testing.T) {
	f := newEngineFixture(t, "")

	supervisor, err := control.LockProfileRecovery(f.root, f.profileID)
	if err != nil {
		t.Fatal(err)
	}
	defer supervisor.Close()

	if _, err := f.connect(testStage); code(err) != CodeEndpointActive {
		t.Fatalf("connect: %v", err)
	}

	if _, err := f.importConfig([]byte("[Interface]\n")); code(err) != CodeEndpointActive {
		t.Fatalf("import: %v", err)
	}

	if len(f.ops.calls) != 0 {
		t.Fatalf("calls %v", f.ops.calls)
	}
}

// A route the helper cannot build is refused before any helper call, as a definite outcome.
func TestConnectAndImportRefuseAnUnsupportedRoute(t *testing.T) {
	f := newEngineFixture(t, "")

	chain, err := f.store.CreateProfileWithRoute("Chain",
		control.RouteDefinition{Topology: control.TopologyDoubleHop, Transport: control.TransportDirect})
	if err != nil {
		t.Fatal(err)
	}

	f.profileID = chain.ID

	_, err = f.connect(testStage)
	if status, c := classify(err, true); status != OpFailed || c != labops.CodeRouteUnsupported {
		t.Fatalf("connect: %v (%s)", err, status)
	}

	if _, err := f.importConfig([]byte("[Interface]\n")); code(err) != labops.CodeRouteUnsupported {
		t.Fatalf("import: %v", err)
	}

	mutating := func(step string) bool { return strings.HasSuffix(step, "!") }
	if len(f.ops.calls) != 0 || slices.ContainsFunc(f.steps, mutating) {
		t.Fatalf("calls %v, steps %v", f.ops.calls, f.steps)
	}

	// Single-hop commands refuse this profile. Desktop endpoint admission reaches the binding check.
	endpoint, err := f.store.CreateEndpoint("Chained", "socks5", chain.ID, 1081)
	if err != nil {
		t.Fatal(err)
	}

	for _, r := range []OperationRequest{
		{Kind: OpConnect, ProfileID: chain.ID, RuntimeID: testRuntime},
		{Kind: OpImportConfig, ProfileID: chain.ID, RuntimeID: testRuntime},
	} {
		if _, err := f.engine.Admit(r); code(err) != labops.CodeRouteUnsupported {
			t.Errorf("admit %s: %v", r.Kind, err)
		}
	}
	for _, r := range []OperationRequest{
		{Kind: OpStartProxy, EndpointID: endpoint.ID},
		{Kind: OpStartProfile, ProfileID: chain.ID},
	} {
		if _, err := f.engine.Admit(r); code(err) != CodeProfileNotBound {
			t.Errorf("admit %s: %v", r.Kind, err)
		}
	}
}

func TestConnectKeepsTheRecoveryLock(t *testing.T) {
	f := newEngineFixture(t, "")

	var locked error

	f.engine.open = func(context.Context, labruntime.RuntimeProvider) labOps {
		if len(f.ops.calls) == 0 && locked == nil {
			lock, err := control.LockProfileRecovery(f.root, f.profileID)
			if err == nil {
				lock.Close()
			}
			locked = err
		}
		return f.ops
	}

	_, _ = f.connect(testStage)

	if !errors.Is(locked, control.ErrProfileSupervised) {
		t.Fatalf("lock during the connect: %v", locked)
	}

	lock, err := control.LockProfileRecovery(f.root, f.profileID)
	if err != nil {
		t.Fatalf("lock after the connect: %v", err)
	}
	lock.Close()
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
	e := newLabEngine(t.TempDir(), labops.Deps{}, nil)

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

	if id, err := f.engine.Admit(OperationRequest{Kind: OpUnbind, ProfileID: f.profileID}); err != nil || id != testRuntime {
		t.Fatalf("unbind: %q %v", id, err)
	}

	if _, err := f.engine.Admit(OperationRequest{Kind: OpUnbind, ProfileID: testProfile}); code(err) != CodeProfileNotBound {
		t.Fatalf("unbind unbound: %v", err)
	}

	if len(f.ops.calls) != 0 {
		t.Fatalf("admission reached the runtime: %v", f.ops.calls)
	}
}

func TestUnbindOnlyWhatHoldsNothing(t *testing.T) {
	f := newEngineFixture(t, "")

	if err := f.engine.Unbind(context.Background(), f.profileID, f.step); err != nil {
		t.Fatal(err)
	}

	if want := "CurrentRuntime,ListReservations,UnbindProfile"; strings.Join(f.ops.calls, ",") != want {
		t.Fatalf("calls %v", f.ops.calls)
	}

	if want := "check_route,unbind!,unbound"; strings.Join(f.steps, ",") != want {
		t.Fatalf("steps %v", f.steps)
	}
}

func TestUnbindRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, f *engineFixture)
		code  string
		steps string
	}{
		{"a hold left", func(_ *testing.T, f *engineFixture) {
			f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}}
		}, labops.CodeReservationHeld, "check_route"},
		{"another helper key", func(_ *testing.T, f *engineFixture) {
			f.ops.helperKey = "2222222222222222222222222222222222222222222222222222222222222222"
		},
			labruntime.CodeRuntimeUntrusted, "check_route"},
		{"another runtime reached", func(_ *testing.T, f *engineFixture) { f.ops.reached = "runtime_00000000000000000000000000000002" },
			labruntime.CodeRuntimeUntrusted, "check_route"},
		{"runtime unreachable", func(_ *testing.T, f *engineFixture) {
			f.ops.errs["CurrentRuntime"] = []error{labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "x")}
		}, labruntime.CodeRuntimeUnavailable, "check_route"},
		{"journal unreadable", func(_ *testing.T, f *engineFixture) {
			f.ops.errs["ListReservations"] = []error{labruntime.Errorf(labops.CodeReservationBusy, "x")}
		}, labops.CodeReservationBusy, "check_route"},
		{"a listener", func(t *testing.T, f *engineFixture) { f.holdServing(t) }, CodeEndpointActive, "check_route"},
		{"a supervisor", func(t *testing.T, f *engineFixture) {
			lock, err := control.LockProfileRecovery(f.root, f.profileID)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
		}, CodeEndpointActive, "check_route"},
		{"a lab left", func(_ *testing.T, f *engineFixture) {
			f.ops.errs["UnbindProfile"] = []error{labruntime.Errorf(labruntime.CodeLabExists, "x")}
		}, labruntime.CodeLabExists, "check_route,unbind!"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newEngineFixture(t, "")
			tc.setup(t, f)

			if err := f.engine.Unbind(context.Background(), f.profileID, f.step); code(err) != tc.code {
				t.Fatalf("unbind: %v", err)
			}

			if strings.Join(f.steps, ",") != tc.steps {
				t.Fatalf("steps %v", f.steps)
			}

			if tc.steps == "check_route" && f.ops.count("UnbindProfile") != 0 {
				t.Fatalf("unbound anyway: %v", f.ops.calls)
			}

			if f.ops.count("ReleaseEgress") != 0 || f.ops.count("DeleteLab") != 0 {
				t.Fatalf("an unbind released or deleted: %v", f.ops.calls)
			}
		})
	}

	f := newEngineFixture(t, "")
	if err := f.engine.Unbind(context.Background(), testProfile, f.step); code(err) != CodeProfileNotBound || len(f.ops.calls) != 0 {
		t.Fatalf("not bound: %v, calls %v", err, f.ops.calls)
	}

	if status, code := classify(labruntime.Errorf(labruntime.CodeLabExists, "x"), true); status != OpFailed || code != labruntime.CodeLabExists {
		t.Fatalf("a lab left reads %s %s", status, code)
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

	view := f.engine.Reconcile(context.Background()).View()

	if view.ObservedAt == nil || view.ErrorCode != "" || len(view.Tunnels) != 1 || view.Tunnels[0] != (ManagedTunnel{ProfileID: f.profileID,
		RuntimeID: testRuntime, Namespace: testNamespace, LabState: control.LabTunnelConfigured, Generation: testGeneration,
		State: RouteReady, DesiredTopology: control.TopologySingleHop, ObservedTopology: control.TopologySingleHop,
		VerifiedTopology: control.TopologySingleHop}) {
		t.Fatalf("tunnels %+v", view)
	}

	if len(view.Reservations) != 1 || view.Reservations[0] != (ReservedIP{ID: testHold, ProfileID: f.profileID,
		RuntimeID: testRuntime, Namespace: testNamespace, Generation: testGeneration, EgressIPv4: "192.0.2.10",
		ReservedAt: time.Unix(100, 0).UTC()}) {
		t.Fatalf("reservations %+v", view.Reservations)
	}

	if len(view.Leases) != 1 || view.Leases[0] != (LeaseStatus{ProfileID: f.profileID, ReservationID: testHold, Prepared: true,
		MonitorHealthy: true}) {
		t.Fatalf("leases %+v", view.Leases)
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
		snapshot.View().Leases[0].Prepared || snapshot.View().Leases[0].MonitorHealthy || snapshot.Routes[0].Generation != "" {
		t.Fatalf("another hold's lease: %+v", snapshot)
	}

	f.ops.errs["ListReservations"] = []error{labruntime.Errorf(labops.CodeReservationJournalCorrupt, "x")}
	if view := f.engine.Reconcile(context.Background()).View(); view.Tunnels[0].State != RouteUnknown ||
		view.ErrorCode != labops.CodeReservationJournalCorrupt || len(view.Reservations) != 0 || len(view.Leases) != 0 {
		t.Fatalf("journal unreadable: %+v", view)
	}

	// A lab whose hold names another namespace shows no generation, even with that hold's lease.
	f.ops.labs[0].Namespace = "egresslab-lab-0000000000000002"
	f.ops.leases = []control.LabLeaseInfo{f.lease(true)}
	if tunnel := f.engine.Reconcile(context.Background()).View().Tunnels[0]; tunnel.Generation != "" || tunnel.State != RouteAttention {
		t.Fatalf("another lab: %+v", tunnel)
	}
	f.ops.labs[0].Namespace = testNamespace

	f.ops.labs, f.ops.holds = nil, [][]control.EgressReservation{nil}
	if snapshot := f.engine.Reconcile(context.Background()); snapshot.Routes[0].State != RouteDisconnected {
		t.Fatalf("nothing left: %+v", snapshot)
	}
}

// Neither a reconcile nor a refresh asks it for its labs or leases.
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

// Every round reads the journal: a hold released or made elsewhere (the lab CLI, say) shows at once,
// and a journal that turns unreadable is not covered by the last read.
func TestRefreshReadsTheJournalAgain(t *testing.T) {
	f := newEngineFixture(t, testNamespace)
	f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}, nil}
	f.ops.labs = []control.LabInfo{{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabTunnelConfigured}}
	f.ops.leases = []control.LabLeaseInfo{f.lease(true)}

	if refreshed := f.engine.Refresh(context.Background(), Snapshot{}, nil); refreshed.ObservedAt != nil || len(f.ops.calls) != 0 {
		t.Fatalf("refreshed before any reconcile: %+v, calls %v", refreshed, f.ops.calls)
	}

	last := f.engine.Reconcile(context.Background())
	if last.Routes[0].State != RouteReady {
		t.Fatalf("reconcile %+v", last.Routes)
	}

	refreshed := f.engine.Refresh(context.Background(), last, nil)
	if f.ops.count("ListReservations") != 2 || len(refreshed.Reservations) != 0 || len(refreshed.View().Leases) != 0 ||
		refreshed.Routes[0].ReservationID != "" || refreshed.Routes[0].State != RouteAttention {
		t.Fatalf("hold released elsewhere: %+v, calls %v", refreshed, f.ops.calls)
	}

	f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}}
	if refreshed := f.engine.Refresh(context.Background(), refreshed, nil); refreshed.Routes[0].State != RouteReady {
		t.Fatalf("hold made elsewhere: %+v", refreshed.Routes)
	}

	f.ops.errs["ListReservations"] = []error{labruntime.Errorf(labops.CodeReservationBusy, "x")}
	broken := f.engine.Refresh(context.Background(), last, nil)
	if broken.JournalErrorCode != labops.CodeReservationBusy || len(broken.Reservations) != 0 ||
		broken.Routes[0].ReservationID != "" || broken.Routes[0].State != RouteUnknown || broken.View().ErrorCode != labops.CodeReservationBusy {
		t.Fatalf("journal unreadable: %+v", broken)
	}

	// A runtime the observer found down is not called; the journal still is.
	calls := f.ops.count("CurrentRuntime")
	down := f.engine.Refresh(context.Background(), last, map[string]string{testRuntime: labruntime.CodeRuntimeUnavailable})
	if f.ops.count("CurrentRuntime") != calls || f.ops.count("ListReservations") != 5 || down.Routes[0].State != RouteUnknown ||
		down.Routes[0].ErrorCode != labruntime.CodeRuntimeUnavailable || len(down.Reservations) != 1 {
		t.Fatalf("down: %+v, calls %v", down, f.ops.calls)
	}
}

func TestRouteSnapshotWithoutSigningKeyReportsMissingSetup(t *testing.T) {
	root := t.TempDir()
	engine := newLabEngine(t.TempDir(), labops.Deps{
		Now:             time.Now,
		OpenKeys:        func(string) (keystore.KeyStore, error) { return keylessStore{}, nil },
		ReservationRoot: func() (string, error) { return root, nil },
	}, nil)
	view := engine.Reconcile(t.Context()).View()
	if view.ErrorCode != CodeReservationKeyMissing || len(view.Reservations) != 0 || len(view.Leases) != 0 {
		t.Fatalf("routes without a signing key: %+v", view)
	}
}

// Ready takes one owner from the binding, the hold, the journal's authority, the trusted runtime and
// the helper running now; a disagreement is attention, an untrusted helper is unread.
func TestReadyNeedsOneOwner(t *testing.T) {
	other := map[string]string{
		"runtime": "runtime_00000000000000000000000000000002",
		"helper":  "helper_00000000000000000000000000000002",
		"key":     "2222222222222222222222222222222222222222222222222222222222222222",
	}

	cases := []struct {
		name   string
		change func(f *engineFixture, hold *control.EgressReservation, lease *control.LabLeaseInfo)
		state  string
		code   string
	}{
		{"one owner", func(*engineFixture, *control.EgressReservation, *control.LabLeaseInfo) {}, RouteReady, ""},
		{"helper key not the pinned one", func(f *engineFixture, _ *control.EgressReservation, _ *control.LabLeaseInfo) {
			f.ops.helperKey = other["key"]
		}, RouteUnknown, labruntime.CodeRuntimeUntrusted},
		{"another runtime reached", func(f *engineFixture, _ *control.EgressReservation, _ *control.LabLeaseInfo) {
			f.ops.reached = other["runtime"]
		}, RouteUnknown, labruntime.CodeRuntimeUntrusted},
		{"hold on another runtime", func(_ *engineFixture, hold *control.EgressReservation, _ *control.LabLeaseInfo) {
			hold.Owner.RuntimeID = other["runtime"]
		}, RouteAttention, ""},
		{"hold under another key", func(_ *engineFixture, hold *control.EgressReservation, _ *control.LabLeaseInfo) {
			hold.PublicKeySHA256 = other["key"]
		}, RouteAttention, ""},
		{"hold of another helper", func(_ *engineFixture, hold *control.EgressReservation, _ *control.LabLeaseInfo) {
			hold.Owner.HelperEpoch = other["helper"]
		}, RouteAttention, ""},
		{"binding of another helper", func(f *engineFixture, _ *control.EgressReservation, _ *control.LabLeaseInfo) {
			f.rebind(testNamespace, other["helper"])
		}, RouteAttention, ""},
		{"another helper running now", func(f *engineFixture, _ *control.EgressReservation, _ *control.LabLeaseInfo) {
			f.ops.helperID = other["helper"]
		}, RouteAttention, ""},
		{"hold of another lab", func(_ *engineFixture, hold *control.EgressReservation, _ *control.LabLeaseInfo) {
			hold.Owner.Namespace = "egresslab-lab-0000000000000002"
		}, RouteAttention, ""},
		{"binding of another lab", func(f *engineFixture, _ *control.EgressReservation, _ *control.LabLeaseInfo) {
			f.rebind("egresslab-lab-0000000000000002", testHelper)
		}, RouteAttention, ""},
		{"lease of another authority", func(_ *engineFixture, _ *control.EgressReservation, lease *control.LabLeaseInfo) {
			lease.AuthorityID = "authority_00000000000000000000000000000002"
		}, RouteAttention, ""},
		{"journal of another authority", func(f *engineFixture, _ *control.EgressReservation, _ *control.LabLeaseInfo) {
			f.ops.authority = "authority_00000000000000000000000000000002"
		}, RouteAttention, ""},
		{"lease of another lab", func(_ *engineFixture, _ *control.EgressReservation, lease *control.LabLeaseInfo) {
			lease.Namespace = "egresslab-lab-0000000000000002"
		}, RouteAttention, ""},
		{"lease of another profile", func(_ *engineFixture, _ *control.EgressReservation, lease *control.LabLeaseInfo) {
			lease.ProfileID = testProfile
		}, RouteAttention, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newEngineFixture(t, testNamespace)
			hold, lease := f.hold(testNamespace), f.lease(true)
			tc.change(f, &hold, &lease)

			f.ops.holds = [][]control.EgressReservation{{hold}}
			f.ops.labs = []control.LabInfo{{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabTunnelConfigured}}
			f.ops.leases = []control.LabLeaseInfo{lease}

			snapshot := f.engine.Reconcile(context.Background())
			if r := snapshot.Routes[0]; r.State != tc.state || r.ErrorCode != tc.code {
				t.Fatalf("route %+v", r)
			}

			if tc.code != "" && f.ops.count("ListLabs") != 0 {
				t.Fatalf("an untrusted helper was read: %v", f.ops.calls)
			}

			if lease := snapshot.View().Leases[0]; strings.HasPrefix(tc.name, "lease") || strings.HasPrefix(tc.name, "journal") {
				if lease.Prepared || lease.MonitorHealthy {
					t.Fatalf("lease %+v", lease)
				}
			}
		})
	}
}

// A traffic window holds the profile longer than an earlier helper waits for it.
func TestSnapshotReadsALeaseAgainWhileTheHelperIsBusy(t *testing.T) {
	busy := labruntime.Errorf(labruntime.CodeLabBusy, "x")

	for name, tc := range map[string]struct {
		wait, read time.Duration
		errs       []error
		state      string
		code       string
		calls      int // 0: not counted
	}{
		"clears":          {time.Minute, time.Minute, []error{busy, busy, busy}, RouteReady, "", 4},
		"budget spent":    {20 * time.Millisecond, time.Minute, slices.Repeat([]error{busy}, 10_000), RouteUnknown, labruntime.CodeLabBusy, 0},
		"another refusal": {time.Minute, time.Minute, []error{labruntime.Errorf(labruntime.CodeLabFaulted, "x"), busy}, RouteUnknown, labruntime.CodeLabFaulted, 1},
		"read ending":     {time.Minute, leaseReadTail, []error{busy, busy}, RouteUnknown, labruntime.CodeLabBusy, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newEngineFixture(t, testNamespace)
			f.engine.leaseReadWait, f.engine.readTimeout = tc.wait, tc.read
			f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}}
			f.ops.labs = []control.LabInfo{{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabTunnelConfigured}}
			f.ops.leases = []control.LabLeaseInfo{f.lease(true)}
			f.ops.errs["LeaseInfo"] = tc.errs

			snapshot := f.engine.Reconcile(context.Background())
			if r := snapshot.Routes[0]; r.State != tc.state || r.ErrorCode != tc.code {
				t.Fatalf("route %+v", r)
			}

			if tc.calls != 0 && f.ops.count("LeaseInfo") != tc.calls {
				t.Fatalf("calls %v", f.ops.calls)
			}
		})
	}
}

// Two profiles each busy for longer than half a route's budget: one budget for the read would leave
// the second unknown.
func TestSnapshotGivesEachRouteItsLeaseBudget(t *testing.T) {
	const otherNamespace = "egresslab-lab-0000000000000002"
	const busyFor = 200 * time.Millisecond // from a profile's first lease read

	f := newEngineFixture(t, testNamespace)
	f.engine.leaseReadWait = 300 * time.Millisecond

	other, err := f.store.CreateProfile("Other")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
		return s.SetBinding(control.RuntimeBinding{ProfileID: other.ID, RuntimeID: testRuntime, Namespace: otherNamespace,
			HelperEpoch: testHelper, UpdatedAt: time.Unix(1, 0)})
	}); err != nil {
		t.Fatal(err)
	}

	otherHold := f.hold(otherNamespace)
	otherHold.ID, otherHold.Owner.ProfileID, otherHold.IPv4 = "reservation_other", other.ID, netip.MustParseAddr("192.0.2.11")

	f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace), otherHold}}
	f.ops.labs = []control.LabInfo{
		{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabTunnelConfigured},
		{ProfileID: other.ID, Namespace: otherNamespace, State: control.LabTunnelConfigured},
	}

	leases := map[string]control.LabLeaseInfo{f.profileID: f.lease(true), other.ID: {ProfileID: other.ID,
		Namespace: otherNamespace, Prepared: true, AuthorityID: testAuthority, ReservationID: otherHold.ID, Healthy: true}}
	first := map[string]time.Time{}

	f.ops.leaseFor = func(profileID string) (control.LabLeaseInfo, error) {
		if first[profileID].IsZero() {
			first[profileID] = time.Now()
		}

		if time.Since(first[profileID]) < busyFor {
			return control.LabLeaseInfo{}, labruntime.Errorf(labruntime.CodeLabBusy, "x")
		}

		return leases[profileID], nil
	}

	snapshot := f.engine.Reconcile(context.Background())
	if len(snapshot.Routes) != 2 {
		t.Fatalf("routes %+v", snapshot.Routes)
	}

	for _, r := range snapshot.Routes {
		if r.State != RouteReady || r.ErrorCode != "" {
			t.Fatalf("route %+v", r)
		}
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

func (f *engineFixture) importConfig(config []byte) (string, error) {
	return f.engine.ImportConfig(context.Background(), f.profileID, testRuntime, config, f.step)
}

func TestImportConfigStages(t *testing.T) {
	f := newEngineFixture(t, "")
	f.ops.helperAhead = control.LabStageConfigInterface - control.LabHelperInterface
	config := []byte("[Interface]\n")

	stage, err := f.importConfig(config)
	if err != nil || stage != testStage || !bytes.Equal(f.ops.staged, config) {
		t.Fatalf("import: %q %v", stage, err)
	}

	if want := []string{"validate", "stage_config!"}; !slices.Equal(f.steps, want) {
		t.Fatalf("steps %v", f.steps)
	}
}

func TestDoubleHopImportChecksHelperAndPreservesRole(t *testing.T) {
	f := newEngineFixture(t, "")
	editState(t, f, func(state map[string]any) {
		state["version"] = 2
		state["profiles"].([]any)[0].(map[string]any)["route"] = map[string]any{
			"topology": control.TopologyDoubleHop, "transport": control.TransportDirect,
		}
	})
	role := control.RouteStageRoleExit
	config := []byte("[Interface]\n")
	request := OperationRequest{Kind: OpImportConfig, ProfileID: f.profileID, RuntimeID: testRuntime, StageRole: role, Config: config}
	if _, err := f.engine.Admit(request); err != nil {
		t.Fatal(err)
	}
	f.ops.helperAhead = control.LabStageConfigInterface - control.LabHelperInterface
	if _, err := f.engine.ImportRouteConfig(context.Background(), f.profileID, testRuntime, role, config, f.step); labruntime.ErrorCode(err) != CodeHelperIncompatible {
		t.Fatalf("legacy helper: %v", err)
	}
	f.ops.helperAhead = control.LabRouteInterface - control.LabHelperInterface
	stage, err := f.engine.ImportRouteConfig(context.Background(), f.profileID, testRuntime, role, config, f.step)
	if err != nil || stage != testStage || f.ops.stagedRole != role || !bytes.Equal(f.ops.staged, config) ||
		f.ops.count("StageRouteConfig") != 1 || f.ops.count("StageConfig") != 0 {
		t.Fatalf("route stage: %q, %s, %v", stage, f.ops.stagedRole, err)
	}
}

func TestImportConfigRefusalsBeforeStaging(t *testing.T) {
	cases := map[string]func(f *engineFixture) string{
		"helper before interface 2": func(f *engineFixture) string {
			f.ops.helperAhead = 0
			return CodeHelperIncompatible
		},
		"profile holds an address": func(f *engineFixture) string {
			f.ops.holds = [][]control.EgressReservation{{f.hold("")}}
			return labops.CodeReservationHeld
		},
		"another runtime reached": func(f *engineFixture) string {
			f.ops.reached = "runtime_00000000000000000000000000000002"
			return labruntime.CodeRuntimeUntrusted
		},
		"another helper key": func(f *engineFixture) string {
			f.ops.helperKey = "2222222222222222222222222222222222222222222222222222222222222222"
			return labruntime.CodeRuntimeUntrusted
		},
		"another helper key before interface 2": func(f *engineFixture) string {
			f.ops.helperAhead = 0
			f.ops.helperKey = "2222222222222222222222222222222222222222222222222222222222222222"
			return labruntime.CodeRuntimeUntrusted
		},
		"profile deleted after admission": func(f *engineFixture) string {
			f.profileID = "profile_ffffffffffffffff"
			return CodeProfileNotFound
		},
		"journal unreadable": func(f *engineFixture) string {
			f.ops.errs["ListReservations"] = []error{labruntime.Errorf(labops.CodeReservationUnavailable, "x")}
			return labops.CodeReservationUnavailable
		},
	}

	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			f := newEngineFixture(t, "")
			f.ops.helperAhead = control.LabStageConfigInterface - control.LabHelperInterface
			want := prepare(f)

			if _, err := f.importConfig([]byte("[Interface]\n")); code(err) != want {
				t.Fatalf("%v, want %s", err, want)
			}

			if f.ops.count("StageConfig") != 0 || slices.Contains(f.steps, "stage_config!") {
				t.Fatalf("staged: %v %v", f.ops.calls, f.steps)
			}
		})
	}
}

func TestImportConfigAdmission(t *testing.T) {
	f := newEngineFixture(t, "")
	config := []byte("[Interface]\n")
	request := OperationRequest{Kind: OpImportConfig, ProfileID: f.profileID, RuntimeID: testRuntime, Config: config}

	if runtimeID, err := f.engine.Admit(request); err != nil || runtimeID != testRuntime {
		t.Fatalf("admit: %q %v", runtimeID, err)
	}

	missing := request
	missing.ProfileID = "profile_ffffffffffffffff"

	untrusted := request
	untrusted.RuntimeID = "runtime_00000000000000000000000000000002"

	for name, tc := range map[string]struct {
		request OperationRequest
		code    string
	}{
		"unknown profile":   {missing, CodeProfileNotFound},
		"untrusted runtime": {untrusted, labruntime.CodeRuntimeUntrusted},
	} {
		if _, err := f.engine.Admit(tc.request); code(err) != tc.code {
			t.Errorf("%s: %v", name, err)
		}
	}

	if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
		if err := s.Trust(control.TrustedRuntime{ID: "runtime_00000000000000000000000000000002", Provider: "wsl",
			Target: "Ubuntu-B", PublicKeySHA256: testKey, TrustedAt: time.Unix(1, 0)}); err != nil {
			return err
		}

		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := f.engine.Admit(untrusted); code(err) != labruntime.CodeOwnershipMismatch {
		t.Fatalf("another runtime than the binding's: %v", err)
	}
}

const spareRuntime = "runtime_00000000000000000000000000000002"

func (f *engineFixture) trustSpare(t *testing.T) {
	t.Helper()

	if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
		return s.Trust(control.TrustedRuntime{ID: spareRuntime, Provider: "wsl", Target: "Ubuntu-B",
			PublicKeySHA256: testKey, TrustedAt: time.Unix(1, 0)})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUntrustAnUnusedRuntime(t *testing.T) {
	f := newEngineFixture(t, "")
	f.trustSpare(t)
	f.ops.holds = [][]control.EgressReservation{{f.hold("")}}
	f.engine.newRuntime = func(string, labruntime.Options) (labruntime.RuntimeProvider, error) {
		return nil, errors.New("the WSL runtime requires Windows")
	}

	if err := f.engine.Untrust(context.Background(), spareRuntime, f.step); err != nil {
		t.Fatal(err)
	}

	if want := "ListReservations,UntrustUnusedRuntime"; strings.Join(f.ops.calls, ",") != want || f.ops.untrusted != spareRuntime {
		t.Fatalf("calls %v of %q", f.ops.calls, f.ops.untrusted)
	}

	if want := []string{"check_runtime", "untrust_runtime!"}; !slices.Equal(f.steps, want) {
		t.Fatalf("steps %v", f.steps)
	}
}

func TestUntrustRefusals(t *testing.T) {
	cases := map[string]struct {
		runtime string
		prepare func(f *engineFixture)
		code    string
	}{
		"bound runtime":   {testRuntime, func(*engineFixture) {}, labops.CodeRuntimeInUse},
		"unknown runtime": {"runtime_00000000000000000000000000000009", func(*engineFixture) {}, labruntime.CodeRuntimeUntrusted},
		"a hold of it": {spareRuntime, func(f *engineFixture) {
			hold := f.hold("")
			hold.Owner.RuntimeID = spareRuntime
			f.ops.holds = [][]control.EgressReservation{{hold}}
		}, CodeRuntimeHoldsAddress},
		"journal unreadable": {spareRuntime, func(f *engineFixture) {
			f.ops.errs["ListReservations"] = []error{labruntime.Errorf(labops.CodeReservationUnavailable, "x")}
		}, labops.CodeReservationUnavailable},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newEngineFixture(t, "")
			f.trustSpare(t)
			tc.prepare(f)

			if err := f.engine.Untrust(context.Background(), tc.runtime, f.step); code(err) != tc.code {
				t.Fatalf("%v, want %s", err, tc.code)
			}

			if f.ops.count("UntrustUnusedRuntime") != 0 || slices.Contains(f.steps, "untrust_runtime!") {
				t.Fatalf("untrusted: %v %v", f.ops.calls, f.steps)
			}
		})
	}
}

func TestUntrustRefusedAtTheWriteFails(t *testing.T) {
	for _, code := range []string{labops.CodeRuntimeInUse, labops.CodeRuntimeReservationHeld} {
		f := newEngineFixture(t, "")
		f.trustSpare(t)
		f.ops.errs["UntrustUnusedRuntime"] = []error{labruntime.Errorf(code, "x")}

		err := f.engine.Untrust(context.Background(), spareRuntime, f.step)
		if status, c := classify(err, true); status != OpFailed || c != code {
			t.Fatalf("%v: %s %s", err, status, c)
		}
	}
}

func TestUntrustAdmission(t *testing.T) {
	f := newEngineFixture(t, "")
	f.trustSpare(t)

	if id, err := f.engine.Admit(OperationRequest{Kind: OpUntrust, RuntimeID: spareRuntime}); err != nil || id != spareRuntime {
		t.Fatalf("admit: %q %v", id, err)
	}

	for runtime, want := range map[string]string{
		testRuntime: labops.CodeRuntimeInUse,
		"runtime_00000000000000000000000000000009": labruntime.CodeRuntimeUntrusted,
	} {
		if _, err := f.engine.Admit(OperationRequest{Kind: OpUntrust, RuntimeID: runtime}); code(err) != want {
			t.Errorf("%s: %v, want %s", runtime, err, want)
		}
	}
}

func (f *engineFixture) holdServing(t *testing.T) {
	t.Helper()
	lock, err := control.LockEndpointServing(f.dataDir, f.store.Endpoints()[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
}

func portListening(port int) bool {
	listener, err := net.Listen("tcp4", net.JoinHostPort(control.EndpointListenHost, strconv.Itoa(port)))
	if err != nil {
		return true
	}
	_ = listener.Close()
	return false
}
