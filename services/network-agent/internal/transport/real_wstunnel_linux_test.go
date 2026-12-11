//go:build linux

package transport_test

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/transport"
	"github.com/VanChung369/egresslab/services/network-agent/internal/transport/wstunnel"
)

// The real-binary run is selected by this variable, naming a root-owned folder that holds the pinned
// wstunnel. It runs as root inside a private network and mount namespace with relay.test in /etc/hosts.
const realDirVariable = "EGRESSLAB_TEST_WSTUNNEL_DIR"

const (
	realSecret   = "0123456789abcdef0123456789abcdef"
	realOtherKey = "fedcba9876543210fedcba9876543210"
	realChildUID = 61001
	realChildGID = 61002
	realPass     = 15 * time.Second
	realRefusal  = 8 * time.Second
)

type realCase struct {
	name      string
	cert      string
	secret    string
	unchecked bool
	pass      bool
}

// Each refusal changes one thing from the valid chain; each control removes only the verify flag.
var realCases = []realCase{
	{name: "valid chain", cert: "valid", secret: realSecret, pass: true},
	{name: "wrong hostname", cert: "wrong-name", secret: realSecret},
	{name: "expired certificate", cert: "expired", secret: realSecret},
	{name: "untrusted CA", cert: "untrusted-ca", secret: realSecret},
	{name: "missing authentication", cert: "valid", secret: realOtherKey},
	{name: "control: wrong hostname unchecked", cert: "wrong-name", secret: realSecret, unchecked: true, pass: true},
	{name: "control: expired unchecked", cert: "expired", secret: realSecret, unchecked: true, pass: true},
	{name: "control: untrusted CA unchecked", cert: "untrusted-ca", secret: realSecret, unchecked: true, pass: true},
}

type realTrust struct {
	path, digest string
}

func TestWSTunnelTLSReal(t *testing.T) {
	dir := os.Getenv(realDirVariable)
	if dir == "" {
		t.Skip("set " + realDirVariable + " in a disposable Linux guest")
	}
	if os.Geteuid() != 0 {
		t.Fatal("needs root")
	}
	pki := newRealPKI(t, dir)
	trust := realTrust{path: pki.path("trust", ".pem")}
	trust.digest = writeReal(t, trust.path, mustRead(t, pki.path("trusted", ".pem")), realPublicMode)
	pki.issue(t, "valid", "trusted", []string{realRelayName}, -realDay, 5*realDay)
	pki.issue(t, "wrong-name", "trusted", []string{realOtherName}, -realDay, 5*realDay)
	pki.issue(t, "expired", "trusted", []string{realRelayName}, -10*realDay, -5*realDay)
	pki.issue(t, "untrusted-ca", "untrusted", []string{realRelayName}, -realDay, 5*realDay)

	for _, tc := range realCases {
		t.Run(tc.name, func(t *testing.T) { runRealCase(t, dir, pki, trust, tc) })
	}
	t.Run("trust modified after pinning", func(t *testing.T) { refuseModifiedTrust(t, dir, pki) })
}

func runRealCase(t *testing.T, dir string, pki *realPKI, trust realTrust, tc realCase) {
	echo := startUDPEcho(t)
	server, serving := startRealServer(t, filepath.Join(dir, "wstunnel"), pki, tc, echo)
	proxy := startCountingProxy(t, server)

	local := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), freePort(t))
	start := pinnedStart(t, dir, trust, wstunnel.Client{Listen: local, Target: echo, RelayPort: proxy.port})
	if tc.unchecked {
		start.Launch.Args = slices.DeleteFunc(slices.Clone(start.Launch.Args), func(a string) bool {
			return a == "--tls-verify-certificate"
		})
	}
	child, err := transport.StartPinnedForTest(t, start)
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	limit := map[bool]time.Duration{true: realPass, false: realRefusal}[tc.pass]
	got := echoes(t, local, limit)
	connections, answered := proxy.connections.Load(), proxy.answered.Load()
	alive, served := child.Alive(), serving()
	t.Logf("echo %v, connections %d, answered %d, child alive %v, server up %v", got, connections, answered, alive, served)
	if got != tc.pass || connections == 0 || !alive || !served || (!tc.pass && answered == 0) {
		t.Fatalf("want echo %v from a live child and server that answered", tc.pass)
	}
	if !child.Stop() {
		t.Fatal("child not confirmed gone")
	}
}

func refuseModifiedTrust(t *testing.T, dir string, pki *realPKI) {
	trust, unused := realTrust{path: pki.path("modified", ".pem")}, netip.MustParseAddrPort("127.0.0.1:9")
	client := wstunnel.Client{Listen: unused, Target: unused, RelayPort: unused.Port()}
	original := mustRead(t, pki.path("trusted", ".pem"))
	trust.digest = writeReal(t, trust.path, original, realPublicMode)
	writeReal(t, trust.path, append(slices.Clone(original), mustRead(t, pki.path("untrusted", ".pem"))...), realPublicMode)
	if _, err := transport.StartPinnedForTest(t, pinnedStart(t, dir, trust, client)); !errors.Is(err, transport.ErrTrustRefused) {
		t.Fatalf("changed trust accepted: %v", err)
	}

	trust.digest = writeReal(t, trust.path, original, realPublicMode)
	if err := os.Chown(trust.path, realChildUID, realChildGID); err != nil {
		t.Fatal(err)
	}
	if _, err := transport.StartPinnedForTest(t, pinnedStart(t, dir, trust, client)); !errors.Is(err, transport.ErrTrustRefused) {
		t.Fatalf("trust owned by the child's user accepted: %v", err)
	}
}

// pinnedStart completes client with the relay, trust file and secret, and builds its launch with the adapter.
func pinnedStart(t *testing.T, dir string, trust realTrust, client wstunnel.Client) transport.PinnedStart {
	t.Helper()
	artifact, ok := wstunnel.Adapter{}.Artifact(runtime.GOARCH)
	if !ok {
		t.Fatal("no pinned artifact for " + runtime.GOARCH)
	}
	client.Relay, client.TrustFile, client.Secret = realRelayName, trust.path, realSecret
	launch, err := wstunnel.Adapter{}.ClientLaunch(client)
	if err != nil {
		t.Fatal(err)
	}
	return transport.PinnedStart{Binary: filepath.Join(dir, "wstunnel"), Artifact: artifact, TrustFile: trust.path,
		TrustDigest: trust.digest, Launch: launch}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
