//go:build windows || linux || darwin

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

func TestServeEndpointArguments(t *testing.T) {
	h := newHarness(t)
	id := "proxy_0123456789abcdef"

	if err := h.run("serve-endpoint", id); err == nil || !strings.Contains(err.Error(), "requires -approve") {
		t.Fatal("unapproved endpoint accepted")
	}

	for _, args := range [][]string{
		{"-approve", "serve-endpoint"},
		{"-approve", "serve-endpoint", "invalid"},
		{"-approve", "serve-endpoint", id, "1080"},
		{"-approve", "-wsl-distro", "Ubuntu-B", "serve-endpoint", id},
		{"-approve", "-runtime", "lima", "serve-endpoint", id},
	} {
		if err := h.run(args...); err == nil {
			t.Fatalf("invalid arguments accepted: %v", args)
		}
	}

	if h.reached != 0 {
		t.Fatal("invalid request reached a runtime")
	}
}

func TestEndpointPlanLifecycle(t *testing.T) {
	h := newHarness(t)
	h.now = time.Now

	h.mustRun("-approve", "init-reservations")

	store, err := control.NewStore(filepath.Join(h.dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	endpoint, err := store.CreateEndpoint("Test SOCKS", "socks5", h.profile.ID, 1080)
	if err != nil {
		t.Fatal(err)
	}

	authority, err := control.OpenReservationAuthority(h.dir, h.keys)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := readEndpointPlan(h.dir, endpoint.ID, authority); err == nil {
		t.Fatal("unverified endpoint accepted")
	}

	setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)

	holds := reservationList(t, h).Reservations
	if len(holds) != 1 {
		t.Fatal("expected one reservation")
	}

	plan, err := readEndpointPlan(h.dir, endpoint.ID, authority)
	if err != nil {
		t.Fatal(err)
	}

	if plan.EndpointID != endpoint.ID || plan.Port != 1080 || plan.ReservationID != holds[0].ID ||
		plan.Owner != holds[0].Owner || plan.IPv4 != holds[0].IPv4.String() || plan.Provider != "wsl" ||
		plan.Target != "Ubuntu-A" {
		t.Fatal("incorrect endpoint resolution")
	}

	if route, err := readEndpointRoute(h.dir, endpoint.ID); err != nil || route != plan.EndpointRoute {
		t.Fatalf("route disagrees with the plan: %v", err)
	}

	if _, err := readEndpointPlan(h.dir, "proxy_ffffffffffffffff", authority); !errors.Is(err, control.ErrNotFound) {
		t.Fatalf("unknown endpoint accepted: %v", err)
	}

	// A released reservation can no longer open streams.
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "release-egress", holds[0].ID)

	if _, err := readEndpointPlan(h.dir, endpoint.ID, authority); !errors.Is(err, control.ErrReservationNotFound) {
		t.Fatalf("released endpoint accepted: %v", err)
	}

	// A later hold on the same helper keeps the route; only the pinned reservation tells them apart.
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "connect-tunnel", h.profile.ID, labNS, cliTestStage)
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)

	next, err := readEndpointPlan(h.dir, endpoint.ID, authority)
	if err != nil || next.ReservationID == plan.ReservationID || next.EndpointRoute != plan.EndpointRoute {
		t.Fatalf("unexpected plan for the later hold: %v", err)
	}

	if _, err := authority.Lookup(plan.ReservationID); !errors.Is(err, control.ErrReservationNotFound) {
		t.Fatalf("the earlier reservation is still held: %v", err)
	}
}

func socksConnectCode(addr, user, pass string, destination netip.AddrPort) (byte, error) {
	c, err := net.DialTimeout("tcp4", addr, 5*time.Second)
	if err != nil {
		return 0, err
	}
	defer c.Close()

	_ = c.SetDeadline(time.Now().Add(10 * time.Second))

	ip := destination.Addr().As4()
	auth := append([]byte{1, byte(len(user))}, user...)
	auth = append(append(auth, byte(len(pass))), pass...)
	request := []byte{5, 1, 0, 1, ip[0], ip[1], ip[2], ip[3], byte(destination.Port() >> 8), byte(destination.Port())}

	reply := make([]byte, 2)

	for _, step := range []struct{ send, want []byte }{{[]byte{5, 1, 2}, []byte{5, 2}}, {auth, []byte{1, 0}}} {
		if _, err := c.Write(step.send); err != nil {
			return 0, err
		}

		if _, err := io.ReadFull(c, reply); err != nil || !bytes.Equal(reply, step.want) {
			return 0, fmt.Errorf("handshake: %v %v", reply, err)
		}
	}

	if _, err := c.Write(request); err != nil {
		return 0, err
	}

	if _, err := io.ReadFull(c, reply); err != nil || reply[0] != 5 {
		return 0, fmt.Errorf("no CONNECT reply: %v %v", reply, err)
	}

	return reply[1], nil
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

var testSocksDestination = netip.MustParseAddrPort("93.184.216.34:443")

type endpointHarness struct {
	*harness
	rt       *fakeRuntime
	store    *control.Store
	endpoint control.ProxyEndpoint
	policy   recoveryPolicy
}

func newEndpointHarness(t *testing.T) *endpointHarness {
	t.Helper()

	return newEndpointHarnessFor(t, "socks5")
}

func newEndpointHarnessFor(t *testing.T, protocol string) *endpointHarness {
	t.Helper()

	h := newHarness(t)
	h.now = time.Now

	h.mustRun("-approve", "init-reservations")

	rt := setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)

	store, err := control.NewStore(filepath.Join(h.dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	// Chosen last: the port stays free only for the moment until the listener binds it.
	endpoint, err := store.CreateEndpoint("Test endpoint", protocol, h.profile.ID, freeLoopbackPort(t))
	if err != nil {
		t.Fatal(err)
	}

	return &endpointHarness{harness: h, rt: rt, store: store, endpoint: endpoint}
}

type runningEndpoint struct {
	Listen, Protocol, Username, Password string
	ReservationID                        string `json:"reservation_id"`

	done <-chan error // the endpoint ended by itself
	stop func() error
}

func (e *runningEndpoint) connect(t *testing.T) byte {
	t.Helper()

	code, err := socksConnectCode(e.Listen, e.Username, e.Password, testSocksDestination)
	if err != nil {
		t.Fatal(err)
	}

	return code
}

// serve starts serve-endpoint in the background and reads its listener.
func (e *endpointHarness) serve(t *testing.T) *runningEndpoint {
	t.Helper()

	return e.serveWith(t, func(s *session) error { return s.serveEndpoint(e.endpoint.ID, e.policy) })
}

func (e *endpointHarness) serveWith(t *testing.T, serve func(*session) error) *runningEndpoint {
	t.Helper()

	output, stdout := io.Pipe()
	d := e.deps()
	d.stdout = stdout

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	done := make(chan error, 1)

	go func() {
		done <- serve(&session{d: d, dataDir: e.dir, ctx: ctx})
		_ = stdout.Close()
	}()

	running := &runningEndpoint{done: done, stop: func() error {
		cancel()
		return <-done
	}}

	if err := json.NewDecoder(output).Decode(running); err != nil {
		t.Fatal(err)
	}

	go func() { _, _ = io.Copy(io.Discard, output) }()

	return running
}

// A running listener re-reads the endpoint after the helper call and the mint: a change during the
// helper call stops the stream before its capability is sent.
func TestServeEndpointRevalidatesEachConnect(t *testing.T) {
	e := newEndpointHarness(t)

	start := e.rt.helperInfoCalls
	e.rt.onHelperInfo = func(call int) {
		// The third call since start: the listener's own, the first CONNECT's, then this one.
		if call == start+3 {
			removeStoredEndpoint(t, e.dir, e.endpoint.ID)
		}
	}

	running := e.serve(t)

	// Allowed: minted and handed to the transport, whose fake refuses to open it.
	if code := running.connect(t); code != 1 {
		t.Fatalf("first CONNECT answered %d", code)
	}

	// The endpoint is deleted while the helper call runs.
	if code := running.connect(t); code != 2 {
		t.Fatalf("CONNECT after the change answered %d", code)
	}

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	if len(e.rt.streamCalls) != 1 || e.rt.streamCalls[0].Claims.Intent.ReservationID != running.ReservationID ||
		e.rt.streamCalls[0].Claims.Intent.DestinationIPv4 != "93.184.216.34" {
		t.Fatalf("unexpected streams: %d", len(e.rt.streamCalls))
	}
}

// Several clients are authorized and opened at once, each with its own capability.
func TestServeEndpointConcurrentClients(t *testing.T) {
	e := newEndpointHarness(t)

	const clients = 3

	arrived := make(chan struct{}, clients)
	release := make(chan struct{})

	e.rt.onStream = func() {
		arrived <- struct{}{}
		<-release
	}

	running := e.serve(t)
	codes := make(chan byte, clients)

	for range clients {
		go func() {
			code, err := socksConnectCode(running.Listen, running.Username, running.Password, testSocksDestination)
			if err != nil {
				t.Error(err)
			}

			codes <- code
		}()
	}

	timeout := time.After(10 * time.Second)

	for range clients {
		select {
		case <-arrived:
		case <-timeout:
			close(release)
			t.Fatal("clients were not served at once")
		}
	}

	close(release)

	for range clients {
		if code := <-codes; code != 1 {
			t.Fatalf("CONNECT answered %d", code)
		}
	}

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	nonces := map[string]bool{}
	for _, c := range e.rt.streamCalls {
		nonces[c.Claims.Nonce] = true
	}

	if len(e.rt.streamCalls) != clients || len(nonces) != clients {
		t.Fatalf("unexpected streams: %d, %d nonces", len(e.rt.streamCalls), len(nonces))
	}
}

// An HTTP CONNECT endpoint is served like a SOCKS5 one: the same plan, credentials and per-CONNECT
// authorization, and a change of protocol while it runs stops new streams.
func TestServeHTTPConnectEndpoint(t *testing.T) {
	e := newEndpointHarnessFor(t, "http-connect")

	running := e.serve(t)
	if running.Protocol != "http-connect" {
		t.Fatalf("served %q", running.Protocol)
	}

	connect := func(user, pass string) int {
		t.Helper()

		c, err := net.DialTimeout("tcp4", running.Listen, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		_ = c.SetDeadline(time.Now().Add(10 * time.Second))

		auth := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
		if _, err := fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %[1]s\r\nProxy-Authorization: Basic %s\r\n\r\n",
			testSocksDestination, auth); err != nil {
			t.Fatal(err)
		}

		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()

		return resp.StatusCode
	}

	if status := connect(running.Username, "wrong"); status != http.StatusProxyAuthRequired {
		t.Fatalf("a wrong password answered %d", status)
	}

	// Minted and handed to the transport, whose fake refuses to open it.
	if status := connect(running.Username, running.Password); status != http.StatusBadGateway {
		t.Fatalf("CONNECT answered %d", status)
	}

	// The stored protocol is part of the route the guard compares: the same endpoint, edited to SOCKS5.
	editStoredEndpoint(t, e.dir, `"protocol": "http-connect"`, `"protocol": "socks5"`)

	if status := connect(running.Username, running.Password); status != http.StatusForbidden {
		t.Fatalf("CONNECT after the endpoint changed answered %d", status)
	}

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	// Read once the listener has ended: one stream, minted before the change.
	if len(e.rt.streamCalls) != 1 || e.rt.streamCalls[0].Claims.Intent.DestinationIPv4 != "93.184.216.34" ||
		e.rt.streamCalls[0].Claims.Intent.ReservationID != running.ReservationID {
		t.Fatalf("unexpected streams: %d", len(e.rt.streamCalls))
	}
}

// editStoredEndpoint rewrites state.json as another process would, replacing the file whole. It
// reports with t.Error, so that a hook running in another goroutine may call it.
func editStoredEndpoint(t *testing.T, dir, old, new string) {
	t.Helper()

	path := filepath.Join(dir, "state.json")

	state, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
		return
	}

	edited := bytes.Replace(state, []byte(old), []byte(new), 1)
	if bytes.Equal(edited, state) {
		t.Errorf("no %s to edit", old)
		return
	}

	tmp := path + ".edit"
	if err := os.WriteFile(tmp, edited, 0o600); err != nil {
		t.Error(err)
		return
	}

	if err := os.Rename(tmp, path); err != nil {
		t.Error(err)
	}
}

// removeStoredEndpoint deletes the endpoint from state.json by hand: the store refuses a served one.
func removeStoredEndpoint(t *testing.T, dir, endpointID string) {
	t.Helper()

	path := filepath.Join(dir, "state.json")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
		return
	}

	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Error(err)
		return
	}

	endpoints, _ := state["endpoints"].([]any)
	kept := []any{}

	for _, endpoint := range endpoints {
		if fields, _ := endpoint.(map[string]any); fields["id"] != endpointID {
			kept = append(kept, endpoint)
		}
	}

	if len(kept) == len(endpoints) {
		t.Errorf("no endpoint %s to remove", endpointID)
		return
	}

	state["endpoints"] = kept

	edited, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Error(err)
		return
	}

	tmp := path + ".edit"
	if err := os.WriteFile(tmp, edited, 0o600); err != nil {
		t.Error(err)
		return
	}

	if err := os.Rename(tmp, path); err != nil {
		t.Error(err)
	}
}

type printedCredentials struct {
	EndpointID string `json:"endpoint_id"`
	Protocol   string
	Listen     string
	Username   string
	Password   string
	Rotated    bool
}

func (e *endpointHarness) credentials(t *testing.T, command string) printedCredentials {
	t.Helper()

	e.mustRun(command, e.endpoint.ID)

	var printed printedCredentials
	if err := json.Unmarshal(e.out.Bytes(), &printed); err != nil {
		t.Fatal(err)
	}

	return printed
}

// An endpoint keeps its credentials across starts until they are rotated; the old ones are refused
// from the next start on.
func TestServeEndpointKeepsItsCredentials(t *testing.T) {
	e := newEndpointHarness(t)

	first := e.serve(t)
	if code := first.connect(t); code != 1 {
		t.Fatalf("CONNECT answered %d", code)
	}

	if err := first.stop(); err != nil {
		t.Fatal(err)
	}

	printed := e.credentials(t, "endpoint-credentials")
	if printed.EndpointID != e.endpoint.ID || printed.Protocol != "socks5" || printed.Listen != first.Listen ||
		printed.Username != first.Username || printed.Password != first.Password || printed.Rotated {
		t.Fatal("endpoint-credentials disagrees with the listener")
	}

	second := e.serve(t)
	if second.Username != first.Username || second.Password != first.Password {
		t.Fatal("a restart changed the credentials")
	}

	if err := second.stop(); err != nil {
		t.Fatal(err)
	}

	rotated := e.credentials(t, "rotate-endpoint-credentials")
	if !rotated.Rotated || rotated.Username == first.Username || rotated.Password == first.Password {
		t.Fatal("the rotation kept the credentials")
	}

	third := e.serve(t)
	if third.Username != rotated.Username || third.Password != rotated.Password {
		t.Fatal("the next start ignored the rotation")
	}

	if _, err := socksConnectCode(third.Listen, first.Username, first.Password, testSocksDestination); err == nil {
		t.Fatal("the rotated-out credentials were accepted")
	}

	if code := third.connect(t); code != 1 {
		t.Fatalf("CONNECT with the new credentials answered %d", code)
	}

	// While it serves, no process replaces what it checks.
	if err := e.run("rotate-endpoint-credentials", e.endpoint.ID); !errors.Is(err, control.ErrEndpointServed) {
		t.Fatalf("rotation while served: %v", err)
	}

	if err := third.stop(); err != nil {
		t.Fatal(err)
	}

	// A rotation finished while the listener starts, before it binds, is the one it serves.
	var during control.EndpointCredentials

	start := e.rt.helperInfoCalls
	e.rt.onHelperInfo = func(call int) {
		if call == start+1 {
			var err error
			if during, err = control.RotateEndpointCredentials(e.dir, e.keys, e.endpoint.ID); err != nil {
				t.Error(err)
			}
		}
	}

	fourth := e.serve(t)
	if during.Password == "" || fourth.Username != during.Username || fourth.Password != during.Password {
		t.Fatal("the listener served credentials rotated out before it bound")
	}

	if err := fourth.stop(); err != nil {
		t.Fatal(err)
	}
}

func TestEndpointCredentialsArguments(t *testing.T) {
	h := newHarness(t)

	for _, args := range [][]string{
		{"endpoint-credentials"},
		{"endpoint-credentials", "proxy_0123456789abcdef", "extra"},
		{"rotate-endpoint-credentials", "../proxy_0123456789abcdef"},
	} {
		if err := h.run(args...); err == nil || !strings.HasPrefix(err.Error(), "usage:") {
			t.Fatalf("%q: %v", args, err)
		}
	}

	if err := h.run("endpoint-credentials", "proxy_0123456789abcdef"); !errors.Is(err, control.ErrNotFound) {
		t.Fatalf("unknown endpoint: %v", err)
	}

	if err := h.run("rotate-endpoint-credentials", "proxy_0123456789abcdef"); !errors.Is(err, control.ErrNotFound) {
		t.Fatalf("rotating an unknown endpoint: %v", err)
	}

	if _, err := os.Stat(filepath.Join(h.dir, "endpoint-credentials", "proxy_0123456789abcdef")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an unknown endpoint got a nonce: %v", err)
	}
}
