package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

var socksDestination = netip.MustParseAddrPort("93.184.216.34:443")

// listenRuntime plays the helper of one profile's lab for the real engine, with the lab CLI's fake
// runtime's checks: it prepares holds through labops.ReserveEgress, revokes them, rebuilds the lab a
// recovery asks for, and opens proxy streams. A helper call it does not implement panics on the nil
// HelperTransport.
type listenRuntime struct {
	labruntime.HelperTransport

	profileID string

	mu         sync.Mutex
	target     string
	info       control.LabHelperInfo
	namespace  string // the profile's lab; empty once deleted
	state      string
	topology   string
	generation string
	labs       int
	tunnels    int
	probeIP    netip.Addr
	probe      *control.LabMultiProbeInfo
	candidate  *control.LabCandidateInfo
	prepared   *control.LabPreparedLeaseInfo
	leaseEdit  func(*control.LabLeaseInfo)
	open       func(control.LabCapability) (labruntime.Stream, error) // nil: an echo stream
	before     func(ctx context.Context, op string) error             // outside the lock, before each recorded call
	calls      []string                                               // every call but the polled HelperInfo and ListLabs
	streams    []control.LabCapability
}

func newListenRuntime(profileID, fingerprint string) *listenRuntime {
	return &listenRuntime{target: "Ubuntu-A", profileID: profileID, namespace: testNamespace, state: control.LabTunnelConfigured,
		generation: testGeneration, labs: 1, tunnels: 1, probeIP: netip.MustParseAddr("8.8.4.4"),
		info: control.LabHelperInfo{RuntimeID: testRuntime, HelperID: testHelper, PublicKeySHA256: fingerprint,
			AuthorizationConfigured: true, Interface: control.LabHelperInterface}}
}

func (r *listenRuntime) update(change func(r *listenRuntime)) {
	r.mu.Lock()
	defer r.mu.Unlock()

	change(r)
}

// fault does what the helper's monitor does: the lab faults and its tunnel and lease are gone.
func (r *listenRuntime) fault() {
	r.update(func(r *listenRuntime) { r.state, r.prepared = control.LabFaulted, nil })
}

func (r *listenRuntime) call(ctx context.Context, op string) error {
	r.mu.Lock()
	r.calls = append(r.calls, op)
	before := r.before
	r.mu.Unlock()

	if before != nil {
		return before(ctx, op)
	}

	return nil
}

// recorded returns the calls from mark on, and the streams opened.
func (r *listenRuntime) recorded(mark int) ([]string, []control.LabCapability) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.calls[mark:]), slices.Clone(r.streams)
}

func (r *listenRuntime) mark() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.calls)
}

func (r *listenRuntime) lab() (string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.namespace, r.state
}

func (r *listenRuntime) Name() string                          { return "wsl:" + r.Target() }
func (r *listenRuntime) Kind() string                          { return "wsl" }
func (r *listenRuntime) Detect(context.Context) error          { return nil }
func (r *listenRuntime) Start(context.Context) error           { return labruntime.ErrNotImplemented }
func (r *listenRuntime) Stop(context.Context) error            { return labruntime.ErrNotImplemented }
func (r *listenRuntime) Transport() labruntime.HelperTransport { return r }

func (r *listenRuntime) Target() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.target
}

func (r *listenRuntime) Status(context.Context) (labruntime.Status, error) {
	return labruntime.Status{Provider: r.Name(), Reachable: true}, nil
}

func (r *listenRuntime) Capabilities(context.Context) (labruntime.Capabilities, error) {
	return labruntime.Capabilities{Provider: r.Name(), AuthorizationConfigured: true, LabLifecycle: true}, nil
}

func (r *listenRuntime) HelperInfo(context.Context) (control.LabHelperInfo, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.info, nil
}

func (r *listenRuntime) ListLabs(context.Context) ([]control.LabInfo, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.namespace == "" {
		return []control.LabInfo{}, nil
	}

	return []control.LabInfo{{ProfileID: r.profileID, Namespace: r.namespace, State: r.state, Topology: r.topology}}, nil
}

func (r *listenRuntime) CreateLab(ctx context.Context, profileID string, _ control.LabCapability) (control.LabInfo, error) {
	if err := r.call(ctx, "CreateLab"); err != nil {
		return control.LabInfo{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.namespace != "" {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeLabExists, "the profile has a lab")
	}

	r.labs++
	r.namespace, r.state, r.generation = fmt.Sprintf("egresslab-lab-%016x", r.labs), control.LabSealed, ""

	return control.LabInfo{ProfileID: profileID, Namespace: r.namespace, State: r.state}, nil
}

func (r *listenRuntime) VerifyLab(ctx context.Context, profileID, namespace string) (control.LabInfo, error) {
	if err := r.call(ctx, "VerifyLab"); err != nil {
		return control.LabInfo{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if namespace != r.namespace {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeLabNotFound, "no lab for this profile")
	}

	return control.LabInfo{ProfileID: profileID, Namespace: namespace, State: r.state, Topology: r.topology}, nil
}

func (r *listenRuntime) DeleteLab(ctx context.Context, profileID, namespace string) (control.LabInfo, error) {
	if err := r.call(ctx, "DeleteLab "+namespace); err != nil {
		return control.LabInfo{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if namespace != r.namespace {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeLabNotFound, "no lab for this profile")
	}

	r.namespace, r.state, r.generation, r.prepared = "", "", "", nil

	return control.LabInfo{ProfileID: profileID, Namespace: namespace, State: control.LabDeleted}, nil
}

func (r *listenRuntime) StageInfo(ctx context.Context, profileID string) (control.LabStageInfo, error) {
	if err := r.call(ctx, "StageInfo"); err != nil {
		return control.LabStageInfo{}, err
	}

	return control.LabStageInfo{ProfileID: profileID, StageID: testStage, Compatible: true}, nil
}

func (r *listenRuntime) ConnectTunnel(ctx context.Context, profileID, namespace, _ string,
	_ control.LabCapability) (control.LabInfo, error) {
	if err := r.call(ctx, "ConnectTunnel"); err != nil {
		return control.LabInfo{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if namespace != r.namespace || r.state != control.LabSealed {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch, "invalid tunnel binding")
	}

	r.tunnels++
	r.generation, r.state = fmt.Sprintf("tunnelgen_%032x", r.tunnels), control.LabTunnelConfigured

	return control.LabInfo{ProfileID: profileID, Namespace: namespace, State: r.state}, nil
}

// policy is called with mu held.
func (r *listenRuntime) policy() control.LabMultiProbePolicy {
	policy := control.LabMultiProbeV2Op
	if r.topology == control.TopologyDoubleHop {
		policy = control.LabRouteProbeOp
	}
	return control.LabMultiProbePolicy{Policy: policy, IdentIPv4: "9.9.9.9", HelperID: r.info.HelperID,
		RuntimeID: r.info.RuntimeID, PublicKeySHA256: r.info.PublicKeySHA256}
}

func (r *listenRuntime) MultiProbeTarget(ctx context.Context, profileID, namespace string) (control.LabMultiProbeTarget, error) {
	if err := r.call(ctx, "MultiProbeTarget"); err != nil {
		return control.LabMultiProbeTarget{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if namespace != r.namespace || r.state != control.LabTunnelConfigured {
		return control.LabMultiProbeTarget{}, labruntime.Errorf(labruntime.CodeInvalidRequest, "no configured tunnel")
	}

	return control.LabMultiProbeTarget{ProfileID: profileID, Namespace: namespace, TunnelGeneration: r.generation, Topology: r.topology,
		LabMultiProbePolicy: r.policy()}, nil
}

// ProbeEgressMulti stamps its observations on the real clock the reservation workflow checks.
func (r *listenRuntime) ProbeEgressMulti(ctx context.Context, profileID, namespace string,
	capability control.LabCapability) (control.LabMultiProbeInfo, error) {
	if err := r.call(ctx, "ProbeEgressMulti"); err != nil {
		return control.LabMultiProbeInfo{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if namespace != r.namespace || r.state != control.LabTunnelConfigured {
		return control.LabMultiProbeInfo{}, labruntime.Errorf(labruntime.CodeLabFaulted, "no configured tunnel")
	}

	now := time.Now().UTC()
	ip := r.probeIP

	r.probe = &control.LabMultiProbeInfo{
		ProfileID:   profileID,
		Namespace:   namespace,
		IPv4:        ip,
		StartedAt:   now,
		FinishedAt:  now,
		ObservedAt:  now,
		HandshakeAt: now.Add(-time.Second),
		Sources: []control.LabMultiProbeSourceInfo{
			{Source: control.LabProbeSource, DestinationIPv4: netip.MustParseAddr(control.LabProbeIPv4), IPv4: ip, ObservedAt: now},
			{Source: control.LabMultiProbeIdentSource, DestinationIPv4: netip.MustParseAddr("9.9.9.9"), IPv4: ip, ObservedAt: now},
		},
		TunnelGeneration: r.generation,
		AttemptNonce:     capability.Claims.Nonce,
	}

	return *r.probe, nil
}

func (r *listenRuntime) ReserveEgressCandidate(ctx context.Context, profileID, namespace string,
	capability control.LabCapability) (control.LabCandidateInfo, error) {
	if err := r.call(ctx, "ReserveEgressCandidate"); err != nil {
		return control.LabCandidateInfo{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	probe := r.probe
	if probe == nil || probe.TunnelGeneration != r.generation {
		return control.LabCandidateInfo{}, labruntime.Errorf(labruntime.CodeEvidenceUnavailable, "no verified evidence")
	}

	r.probe = nil
	r.candidate = &control.LabCandidateInfo{
		LabMultiProbeTarget: control.LabMultiProbeTarget{ProfileID: profileID, Namespace: namespace,
			TunnelGeneration: r.generation, Topology: r.topology, LabMultiProbePolicy: r.policy()},
		EvidenceNonce:    probe.AttemptNonce,
		ReservationNonce: capability.Claims.Nonce,
		IPv4:             probe.IPv4,
		ObservedAt:       probe.ObservedAt,
		ExpiresAt:        probe.ObservedAt.Add(60 * time.Second),
	}

	return *r.candidate, nil
}

func (r *listenRuntime) PrepareEgressLease(ctx context.Context, _, _ string,
	capability control.LabCapability) (control.LabPreparedLeaseInfo, error) {
	if err := r.call(ctx, "PrepareEgressLease"); err != nil {
		return control.LabPreparedLeaseInfo{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.candidate == nil || r.candidate.TunnelGeneration != r.generation {
		return control.LabPreparedLeaseInfo{}, labruntime.Errorf(labruntime.CodeEvidenceUnavailable, "candidate unavailable")
	}

	r.prepared = &control.LabPreparedLeaseInfo{LabCandidateInfo: *r.candidate, AuthorityID: capability.Claims.Intent.AuthorityID,
		ReservationID: capability.Claims.Intent.ReservationID, PreparationNonce: capability.Claims.Nonce}
	r.candidate = nil

	return *r.prepared, nil
}

func (r *listenRuntime) LeaseInfo(ctx context.Context, profileID, namespace string) (control.LabLeaseInfo, error) {
	if err := r.call(ctx, "LeaseInfo"); err != nil {
		return control.LabLeaseInfo{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	switch {
	case namespace != r.namespace:
		return control.LabLeaseInfo{}, labruntime.Errorf(labruntime.CodeLabNotFound, "no lab for this profile")
	case r.state == control.LabFaulted:
		return control.LabLeaseInfo{}, labruntime.Errorf(labruntime.CodeLabFaulted, "lab is faulted; delete the lab")
	}

	lease := control.LabLeaseInfo{ProfileID: profileID, Namespace: namespace, Topology: r.topology}
	if p := r.prepared; p != nil && p.TunnelGeneration == r.generation {
		lease.Prepared, lease.AuthorityID, lease.ReservationID, lease.Healthy = true, p.AuthorityID, p.ReservationID, true
	}

	if r.leaseEdit != nil {
		r.leaseEdit(&lease)
	}

	return lease, nil
}

// RevokeEgressLease retires the hold's generation: the live tunnel's if it is still up, else one the
// helper already removed.
func (r *listenRuntime) RevokeEgressLease(ctx context.Context, _, namespace string,
	capability control.LabCapability) (control.LabRevokedLeaseInfo, error) {
	if err := r.call(ctx, "RevokeEgressLease"); err != nil {
		return control.LabRevokedLeaseInfo{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	intent := capability.Claims.Intent

	if namespace == r.namespace && intent.TunnelGeneration == r.generation && r.state == control.LabTunnelConfigured {
		r.state, r.generation, r.prepared = control.LabSealed, "", nil
	}

	return control.LabRevokedLeaseInfo{Intent: intent, HelperID: r.info.HelperID, PublicKeySHA256: r.info.PublicKeySHA256,
		RevocationNonce: capability.Claims.Nonce, GenerationRetired: true}, nil
}

func (r *listenRuntime) OpenProxyStream(_ context.Context, c control.LabCapability) (labruntime.Stream, error) {
	r.mu.Lock()
	if r.topology == control.TopologyDoubleHop && (r.state != control.LabTunnelConfigured || r.prepared == nil) {
		r.mu.Unlock()
		return nil, labruntime.Errorf(labruntime.CodeLabFaulted, "lab is faulted")
	}
	r.streams = append(r.streams, c)
	open := r.open
	r.mu.Unlock()

	if open != nil {
		return open(c)
	}

	return newEchoStream(), nil
}

// echoStream plays a destination that sends back what it gets, each byte twice if double, and ends its
// side at the client's FIN.
type echoStream struct {
	r      *io.PipeReader
	w      *io.PipeWriter
	double bool
	fin    atomic.Bool
	done   chan struct{}
	once   sync.Once
}

func newEchoStream() labruntime.Stream {
	r, w := io.Pipe()
	return &echoStream{r: r, w: w, done: make(chan struct{})}
}

func newDoublingEcho() labruntime.Stream {
	s := newEchoStream().(*echoStream)
	s.double = true

	return s
}

func twice(p []byte) []byte {
	out := make([]byte, 0, 2*len(p))
	for _, b := range p {
		out = append(out, b, b)
	}

	return out
}

func (s *echoStream) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err == io.EOF {
		s.fin.Store(true)
	}

	return n, err
}

func (s *echoStream) Write(p []byte) (int, error) {
	if !s.double {
		return s.w.Write(p)
	}

	if _, err := s.w.Write(twice(p)); err != nil {
		return 0, err
	}

	return len(p), nil
}

func (s *echoStream) CloseWrite() error { return s.w.Close() }

func (s *echoStream) Close() error {
	s.once.Do(func() { close(s.done) })
	_ = s.w.Close()

	return s.r.Close()
}

func (s *echoStream) BoundAddr() netip.AddrPort { return netip.MustParseAddrPort("10.0.0.2:40000") }
func (s *echoStream) Done() <-chan struct{}     { return s.done }
func (s *echoStream) ReadEndedByFin() bool      { return s.fin.Load() }
func (s *echoStream) Exited() <-chan struct{}   { return s.done }

// socksAnswer: auth is the authentication status, reply the CONNECT's reply code once that passed,
// and conn the tunnel once both did.
type socksAnswer struct {
	conn        net.Conn
	auth, reply byte
}

func socksConnect(addr string, served control.EndpointCredentials, destination netip.AddrPort) (socksAnswer, error) {
	ip := destination.Addr().As4()
	return socksRequest(addr, served, append([]byte{1}, ip[:]...), destination.Port())
}

func socksConnectName(addr string, served control.EndpointCredentials, name string, port uint16) (socksAnswer, error) {
	return socksRequest(addr, served, append([]byte{3, byte(len(name))}, name...), port)
}

// socksRequest sends a CONNECT to address, an ATYP and its address bytes.
func socksRequest(addr string, served control.EndpointCredentials, address []byte, port uint16) (socksAnswer, error) {
	c, err := net.DialTimeout("tcp4", addr, 5*time.Second)
	if err != nil {
		return socksAnswer{}, err
	}

	_ = c.SetDeadline(time.Now().Add(20 * time.Second))

	fail := func(answer socksAnswer, err error) (socksAnswer, error) {
		_ = c.Close()
		return answer, err
	}

	reply := make([]byte, 2)
	if _, err := c.Write([]byte{5, 1, 2}); err != nil {
		return fail(socksAnswer{}, err)
	}

	if _, err := io.ReadFull(c, reply); err != nil || !bytes.Equal(reply, []byte{5, 2}) {
		return fail(socksAnswer{}, fmt.Errorf("method: %v %v", reply, err))
	}

	auth := append([]byte{1, byte(len(served.Username))}, served.Username...)
	auth = append(append(auth, byte(len(served.Password))), served.Password...)

	if _, err := c.Write(auth); err != nil {
		return fail(socksAnswer{}, err)
	}

	if _, err := io.ReadFull(c, reply); err != nil || reply[0] != 1 {
		return fail(socksAnswer{}, fmt.Errorf("authentication: %v %v", reply, err))
	}

	if reply[1] != 0 {
		return fail(socksAnswer{auth: reply[1]}, nil)
	}

	request := append(append([]byte{5, 1, 0}, address...), byte(port>>8), byte(port))
	if _, err := c.Write(request); err != nil {
		return fail(socksAnswer{}, err)
	}

	answer := make([]byte, 10) // VER REP RSV ATYP, an IPv4 address and a port
	if _, err := io.ReadFull(c, answer); err != nil {
		return fail(socksAnswer{}, fmt.Errorf("CONNECT answered %v %v", answer, err))
	}

	if answer[1] != 0 {
		return fail(socksAnswer{reply: answer[1]}, nil)
	}

	return socksAnswer{conn: c}, nil
}

func echoThrough(t *testing.T, addr string, served control.EndpointCredentials, payload []byte) {
	t.Helper()

	if echoed := exchange(t, addr, served, payload); !bytes.Equal(echoed, payload) {
		t.Fatalf("%d of %d bytes echoed", len(echoed), len(payload))
	}
}

func exchange(t *testing.T, addr string, served control.EndpointCredentials, payload []byte) []byte {
	t.Helper()

	answer, err := socksConnect(addr, served, socksDestination)

	return relayed(t, answer, err, payload)
}

// relayed sends payload through an answered CONNECT, ends its side, and returns all that came back.
func relayed(t *testing.T, answer socksAnswer, err error, payload []byte) []byte {
	t.Helper()

	if err != nil || answer.conn == nil {
		t.Fatalf("CONNECT: %+v %v", answer, err)
	}
	defer answer.conn.Close()

	go func() {
		_, _ = answer.conn.Write(payload)
		_ = answer.conn.(*net.TCPConn).CloseWrite()
	}()

	back, err := io.ReadAll(answer.conn)
	if err != nil {
		t.Fatalf("%d bytes back: %v", len(back), err)
	}

	return back
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()

	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	return l.Addr().(*net.TCPAddr).Port
}

func loopbackAddr(port int) string {
	return net.JoinHostPort(control.EndpointListenHost, strconv.Itoa(port))
}

// listenFixture runs the engine's own listenEndpoint against listenRuntime, with the profile's hold
// prepared by labops.ReserveEgress in the fixture's authority.
type listenFixture struct {
	*engineFixture
	rt         *listenRuntime
	keys       fakeKeys
	access     endpointAccess
	endpointID string
	port       int
	holdID     string
	began      time.Time
}

// clockRefusals: what the reservation workflow answers to a wall-clock step of over a second, which
// WSL makes about every minute, as error text or as the code an operation logs.
var clockRefusals = []string{
	control.ErrReservationCandidateInvalid.Error(), control.ErrReservationCandidateExpired.Error(),
	labops.CodeReservationInvalid, labops.CodeReservationExpired,
}

// skipIfClockStepped skips a failing test whose failure shows such a refusal, if such a step happened
// since began.
func skipIfClockStepped(t *testing.T, began time.Time, failure string) {
	t.Helper()

	step := time.Now().Round(0).Sub(began.Round(0)) - time.Since(began)
	if step.Abs() <= time.Second {
		return
	}

	for _, refusal := range clockRefusals {
		if strings.Contains(failure, refusal) {
			t.Skipf("the wall clock stepped %v during the test and a reservation was refused: %s", step, refusal)
		}
	}
}

func newListenFixture(t *testing.T) *listenFixture {
	t.Helper()
	return newListenFixtureForTopology(t, false)
}

func newListenFixtureForTopology(t *testing.T, doubleHop bool) *listenFixture {
	t.Helper()

	f := &listenFixture{engineFixture: newEngineFixture(t, testNamespace), keys: fakeKeys{seed: 7}, began: time.Now()}

	public, err := f.keys.PublicKey()
	if err != nil {
		t.Fatal(err)
	}

	fingerprint := control.LabPublicKeySHA256(public)

	// The engine fixture trusts the runtime with a placeholder key; the authority binds this one.
	if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
		return s.Trust(control.TrustedRuntime{ID: testRuntime, Provider: "wsl", Target: "Ubuntu-A",
			PublicKeySHA256: fingerprint, TrustedAt: time.Unix(1, 0)})
	}); err != nil {
		t.Fatal(err)
	}

	f.rt = newListenRuntime(f.profileID, fingerprint)
	if doubleHop {
		setFixtureDoubleHop(t, f.engineFixture)
		f.rt.topology = control.TopologyDoubleHop
		f.rt.info.Interface = control.LabRouteTrafficInterface
		f.engine.open = f.engine.openSession
	}

	f.engine.deps.OpenKeys = func(string) (keystore.KeyStore, error) { return f.keys, nil }
	f.engine.newRuntime = func(string, labruntime.Options) (labruntime.RuntimeProvider, error) { return f.rt, nil }
	f.engine.stopWait = 5 * time.Second

	session := &labops.Session{Deps: f.engine.deps, DataDir: f.dataDir, Provider: f.rt, Ctx: context.Background()}
	if _, err := session.InitReservations(); err != nil {
		t.Fatal(err)
	}

	reserve := session.ReserveEgress
	if doubleHop {
		reserve = session.ReserveMonitoredRouteEgress
	}
	reserved, err := reserve(f.profileID, testNamespace)
	if err != nil {
		skipIfClockStepped(t, f.began, err.Error())
		t.Fatal(err)
	}

	f.holdID = reserved.Reservation.ID

	for _, endpoint := range f.store.Endpoints() {
		if err := f.store.DeleteEndpoint(endpoint.ID); err != nil {
			t.Fatal(err)
		}
	}

	// Chosen last: the port stays free only until the listener binds it.
	f.port = freeLoopbackPort(t)

	endpoint, err := f.store.CreateEndpoint("Local", control.ProxyProtocolSOCKS5, f.profileID, f.port)
	if err != nil {
		t.Fatal(err)
	}

	f.endpointID = endpoint.ID
	f.access = endpointAccess{dataDir: f.dataDir, registry: f.engine.endpoints, openKeys: func(_ context.Context, dir string) (keystore.KeyStore, error) { return f.engine.deps.OpenKeys(dir) },
		credentialsWait: time.Second}

	// Before TempDir's removal: a served endpoint keeps its serving lock open.
	t.Cleanup(func() { _ = f.engine.endpoints.stopAll([]string{f.endpointID}, 5*time.Second) })

	return f
}

func (f *listenFixture) start() error {
	f.steps = nil
	return f.engine.StartEndpoint(context.Background(), f.endpointID, f.step)
}

func (f *listenFixture) stop() error {
	f.steps = nil
	return f.engine.StopEndpoint(context.Background(), f.endpointID, f.step)
}

func (f *listenFixture) itemOf(t *testing.T, endpointID string, snapshot Snapshot) EndpointStatus {
	t.Helper()

	view := f.access.view(snapshot)
	if view.ErrorCode != "" {
		t.Fatalf("view %+v", view)
	}

	for _, item := range view.Items {
		if item.EndpointID == endpointID {
			return item
		}
	}

	t.Fatalf("%s is not in the view %+v", endpointID, view)

	return EndpointStatus{}
}

func (f *listenFixture) item(t *testing.T, snapshot Snapshot) EndpointStatus {
	t.Helper()

	if view := f.access.view(snapshot); len(view.Items) != 1 {
		t.Fatalf("view %+v", view)
	}

	return f.itemOf(t, f.endpointID, snapshot)
}

func (f *listenFixture) credentials(t *testing.T, endpointID string) control.EndpointCredentials {
	t.Helper()

	read := f.access.credentials(t.Context(), endpointID)
	if read.err != nil {
		t.Fatal(read.err)
	}

	return read.credentials
}

// holds reads the authority's journal; a recovery that finds it read meanwhile asks again.
func (f *listenFixture) holds(t *testing.T) []control.EgressReservation {
	t.Helper()

	authority, err := control.OpenReservationAuthority(f.root, f.keys)
	if err != nil {
		t.Fatal(err)
	}

	holds, err := authority.List()
	if err != nil {
		t.Fatal(err)
	}

	return holds
}

func countCalls(calls []string, op string) int {
	n := 0

	for _, call := range calls {
		if strings.Fields(call)[0] == op {
			n++
		}
	}

	return n
}

// requireHold: listenEndpoint never releases a reservation, whether it serves or refuses.
func (f *listenFixture) requireHold(t *testing.T) {
	t.Helper()

	if holds := f.holds(t); len(holds) != 1 || holds[0].ID != f.holdID {
		t.Fatalf("holds %+v", holds)
	}

	if calls, _ := f.rt.recorded(0); countCalls(calls, "RevokeEgressLease") != 0 {
		t.Fatalf("calls %v", calls)
	}
}

func TestListenEndpointServesItsHold(t *testing.T) {
	f := newListenFixture(t)

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	if want := []string{"check_endpoint", "listen", "listening"}; !slices.Equal(f.steps, want) {
		t.Fatalf("steps %v", f.steps)
	}

	for _, c := range []struct {
		name     string
		snapshot Snapshot
		want     string
	}{
		{"no reconcile yet", Snapshot{}, EndpointListening},
		{"route ready on its hold", readRoutes(f.profileID, RouteReady, f.holdID), EndpointReady},
	} {
		got := f.item(t, c.snapshot)
		if got.State != c.want || got.ReservationID != f.holdID || got.Port != f.port || got.StartedAt == nil ||
			got.Metrics == nil || *got.Metrics != (labops.ProxyMetricsView{}) {
			t.Fatalf("%s: %+v", c.name, got)
		}
	}

	served := f.credentials(t, f.endpointID)
	addr := loopbackAddr(f.port)

	wrong := served
	wrong.Password += "x"

	if answer, err := socksConnect(addr, wrong, socksDestination); answer != (socksAnswer{auth: 1}) || err != nil {
		t.Fatalf("wrong credentials: %+v, %v", answer, err)
	}

	if _, streams := f.rt.recorded(0); len(streams) != 0 {
		t.Fatalf("a refused client opened %d streams", len(streams))
	}

	// Past one 32 KiB relay buffer; the answer is twice as long, so the directions' counts differ.
	f.rt.update(func(r *listenRuntime) {
		r.open = func(control.LabCapability) (labruntime.Stream, error) { return newDoublingEcho(), nil }
	})

	sent := bytes.Repeat([]byte("egresslab"), 5000)
	if back := exchange(t, addr, served, sent); !bytes.Equal(back, twice(sent)) {
		t.Fatalf("%d bytes back for %d", len(back), len(sent))
	}

	if _, streams := f.rt.recorded(0); len(streams) != 1 || streams[0].Claims.Intent.ReservationID != f.holdID {
		t.Fatalf("streams %+v", streams)
	}

	want := labops.ProxyMetricsView{Accepted: 2, Failures: 1, BytesSent: int64(len(sent)), BytesReceived: int64(2 * len(sent))}

	var got labops.ProxyMetricsView
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if got = *f.item(t, Snapshot{}).Metrics; got == want {
			break
		}
	}

	if got != want {
		t.Fatalf("metrics %+v, want %+v", got, want)
	}

	listenerID := f.item(t, Snapshot{}).ListenerID

	if err := f.stop(); err != nil {
		t.Fatal(err)
	}

	if want := []string{"stop_listener!", "stopped"}; !slices.Equal(f.steps, want) {
		t.Fatalf("stop steps %v", f.steps)
	}

	if got := f.item(t, readRoutes(f.profileID, RouteReady, f.holdID)); got.State != EndpointStopped || got.Metrics != nil {
		t.Fatalf("after the stop: %+v", got)
	}

	if portListening(f.port) {
		t.Fatal("the port is still bound")
	}

	_, serving, err := control.ServedEndpointCredentials(f.dataDir, f.keys, f.endpointID)
	if err != nil {
		t.Fatalf("the serving lock is still held: %v", err)
	}
	_ = serving.Close()

	f.requireHold(t)

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	if got := f.item(t, Snapshot{}); got.ReservationID != f.holdID || got.ListenerID == listenerID ||
		got.Metrics == nil || *got.Metrics != (labops.ProxyMetricsView{}) {
		t.Fatalf("restarted: %+v", got)
	}
}

// Each refusal leaves nothing claimed, bound, locked or released: once its cause is undone, the
// endpoint starts.
func TestListenEndpointRefusals(t *testing.T) {
	takePort := func(t *testing.T, f *listenFixture) func() {
		l, err := net.Listen("tcp4", loopbackAddr(f.port))
		if err != nil {
			t.Fatal(err)
		}
		return func() { _ = l.Close() }
	}

	serveElsewhere := func(t *testing.T, f *listenFixture) func() {
		_, serving, err := control.ServedEndpointCredentials(f.dataDir, f.keys, f.endpointID)
		if err != nil {
			t.Fatal(err)
		}
		return func() { _ = serving.Close() }
	}

	// With recovery on, the first endpoint also takes the profile's recovery lock.
	recoveryOn := func(refuse func(t *testing.T, f *listenFixture) func()) func(t *testing.T, f *listenFixture) func() {
		return func(t *testing.T, f *listenFixture) func() {
			if err := f.engine.policies.set(f.profileID, labops.RecoveryPolicy{Enabled: true, SameIP: true, MaxAttempts: 3},
				func(string) bool { return true }); err != nil {
				t.Fatal(err)
			}
			return refuse(t, f)
		}
	}

	cases := []struct {
		name   string
		refuse func(t *testing.T, f *listenFixture) (undo func())
		code   string
		steps  []string
	}{
		{"lease not prepared", func(t *testing.T, f *listenFixture) func() {
			f.rt.update(func(r *listenRuntime) { r.leaseEdit = func(l *control.LabLeaseInfo) { l.Prepared = false } })
			return func() { f.rt.update(func(r *listenRuntime) { r.leaseEdit = nil }) }
		}, labops.CodeLeasePreparationUnconfirmed, []string{"check_endpoint"}},

		{"helper restarted", func(t *testing.T, f *listenFixture) func() {
			f.rt.update(func(r *listenRuntime) { r.info.HelperID = "helper_00000000000000000000000000000002" })
			return func() { f.rt.update(func(r *listenRuntime) { r.info.HelperID = testHelper }) }
		}, labruntime.CodeRuntimeUntrusted, []string{"check_endpoint"}},

		{"runtime reached at another target", func(t *testing.T, f *listenFixture) func() {
			f.rt.update(func(r *listenRuntime) { r.target = "Ubuntu-B" })
			return func() { f.rt.update(func(r *listenRuntime) { r.target = "Ubuntu-A" }) }
		}, labruntime.CodeRuntimeUntrusted, []string{"check_endpoint"}},

		{"no reservation authority", func(t *testing.T, f *listenFixture) func() {
			root := f.engine.deps.ReservationRoot
			f.engine.deps.ReservationRoot = nil
			return func() { f.engine.deps.ReservationRoot = root }
		}, labops.CodeReservationUnavailable, []string{"check_endpoint"}},

		{"unreadable recovery policies", func(t *testing.T, f *listenFixture) func() {
			path := filepath.Join(f.dataDir, recoveryPoliciesFile)
			if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			return func() { _ = os.Remove(path) }
		}, CodeRecoveryPolicyUnavailable, []string{"check_endpoint"}},

		{"port taken", takePort, labruntime.CodeInternal, []string{"check_endpoint", "listen"}},
		{"served by another process", serveElsewhere, CodeEndpointActive, []string{"check_endpoint", "listen"}},
		{"port taken, recovery on", recoveryOn(takePort), labruntime.CodeInternal, []string{"check_endpoint", "listen"}},
		{"served by another process, recovery on", recoveryOn(serveElsewhere), CodeEndpointActive,
			[]string{"check_endpoint", "listen"}},

		{"recovery locked by another process", recoveryOn(func(t *testing.T, f *listenFixture) func() {
			lock, err := f.engine.lockRecovery(f.profileID)
			if err != nil {
				t.Fatal(err)
			}
			return func() { _ = lock.Close() }
		}), labops.CodeProfileSupervised, []string{"check_endpoint", "listen"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newListenFixture(t)
			undo := c.refuse(t, f)

			if err := f.start(); code(err) != c.code || !slices.Equal(f.steps, c.steps) {
				undo()
				t.Fatalf("got %v, steps %v; want %s, steps %v", err, f.steps, c.code, c.steps)
			}

			undo()

			f.engine.endpoints.mu.Lock()
			profile, supervisors := f.engine.endpoints.profiles[f.profileID], len(f.engine.endpoints.supervisors)
			f.engine.endpoints.mu.Unlock()

			if f.engine.endpoints.active(f.endpointID) || profile != nil || supervisors != 0 {
				t.Fatalf("a refused start stays claimed: %+v, %d supervisors", profile, supervisors)
			}

			if portListening(f.port) {
				t.Fatal("a refused start left the port bound")
			}

			if _, streams := f.rt.recorded(0); len(streams) != 0 {
				t.Fatalf("%d streams opened", len(streams))
			}

			f.requireHold(t)

			if err := f.start(); err != nil {
				t.Fatalf("after the refusal: %v", err)
			}

			if got := f.item(t, Snapshot{}); got.State != EndpointListening || got.ReservationID != f.holdID {
				t.Fatalf("after the refusal: %+v", got)
			}
		})
	}
}

// A listener still ending after its stop's wait keeps the serving lock, so the endpoint can't be deleted
// until it has ended.
func TestEndpointDeleteWaitsOutAStopThatOutlastedItsWait(t *testing.T) {
	f := newListenFixture(t)
	stuck, release := make(chan struct{}), make(chan struct{})
	opened := sync.OnceFunc(func() { close(stuck) })
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	f.rt.update(func(r *listenRuntime) {
		r.open = func(control.LabCapability) (labruntime.Stream, error) {
			opened()
			<-release
			return newEchoStream(), nil
		}
	})

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	credentials := f.credentials(t, f.endpointID)
	go func() { _, _ = socksConnect(loopbackAddr(f.port), credentials, socksDestination) }()
	awaitClosed(t, "a stream that never opens", stuck)

	f.engine.stopWait = 200 * time.Millisecond
	if err := f.stop(); code(err) != labruntime.CodeStateUncertain {
		t.Fatalf("stop: %v", err)
	}

	if err := f.store.DeleteEndpoint(f.endpointID); !errors.Is(err, control.ErrEndpointServed) {
		t.Fatalf("delete while the listener ends: %v", err)
	}

	unblock()
	eventually(t, "the listener to end", func() bool { return !f.engine.endpoints.active(f.endpointID) })

	if err := f.store.DeleteEndpoint(f.endpointID); err != nil {
		t.Fatalf("delete once the listener ended: %v", err)
	}
}
