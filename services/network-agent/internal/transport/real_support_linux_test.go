//go:build linux

package transport_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

const (
	realRelayName  = "relay.test"
	realOtherName  = "other.test"
	realPublicMode = 0o644
	realDirMode    = 0o755
	realKeyMode    = 0o600
	realDay        = 24 * time.Hour
)

type realPKI struct {
	dir string
	ca  map[string]*x509.Certificate
	key map[string]*ecdsa.PrivateKey
}

func newRealPKI(t *testing.T, parent string) *realPKI {
	t.Helper()
	dir, err := os.MkdirTemp(parent, "pki-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, realDirMode); err != nil {
		t.Fatal(err)
	}
	p := &realPKI{dir: dir, ca: map[string]*x509.Certificate{}, key: map[string]*ecdsa.PrivateKey{}}
	for _, name := range []string{"trusted", "untrusted"} {
		p.issue(t, name, "", nil, -realDay, 10*realDay)
	}
	return p
}

// issue writes NAME.pem (and NAME.key) signed by the CA called by, or self-signed as a CA when by is empty.
func (p *realPKI) issue(t *testing.T, name, by string, hosts []string, from, until time.Duration) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial.Add(serial, big.NewInt(1)), Subject: pkix.Name{CommonName: "egresslab test " + name},
		NotBefore: now.Add(from), NotAfter: now.Add(until), DNSNames: hosts, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	parent, signer := template, key
	if by == "" {
		template.IsCA, template.KeyUsage, template.ExtKeyUsage = true, x509.KeyUsageCertSign, nil
	} else {
		parent, signer = p.ca[by], p.key[by]
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	p.ca[name], p.key[name] = cert, key
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	writeReal(t, p.path(name, ".key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), realKeyMode)
	return writeReal(t, p.path(name, ".pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), realPublicMode)
}

func (p *realPKI) path(name, suffix string) string {
	return filepath.Join(p.dir, name+suffix)
}

func writeReal(t *testing.T, path string, data []byte, mode os.FileMode) string {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func freePort(t *testing.T) uint16 {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return uint16(l.Addr().(*net.TCPAddr).Port)
}

func startUDPEcho(t *testing.T) netip.AddrPort {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buffer := make([]byte, 2048)
		for {
			n, from, err := conn.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			_, _ = conn.WriteToUDP(buffer[:n], from)
		}
	}()
	return conn.LocalAddr().(*net.UDPAddr).AddrPort()
}

// countingProxy stands between client and server, so a refusal is known to follow a connection the
// server answered.
type countingProxy struct {
	port        uint16
	connections atomic.Int64
	answered    atomic.Int64
}

func startCountingProxy(t *testing.T, server string) *countingProxy {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	p := &countingProxy{port: uint16(l.Addr().(*net.TCPAddr).Port)}
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			p.connections.Add(1)
			go p.relay(in, server)
		}
	}()
	return p
}

func (p *countingProxy) relay(in net.Conn, server string) {
	defer in.Close()
	out, err := net.Dial("tcp4", server)
	if err != nil {
		return
	}
	defer out.Close()
	go func() { _, _ = io.Copy(out, in) }()
	buffer, answered := make([]byte, 32<<10), false
	for {
		n, err := out.Read(buffer)
		if n > 0 && !answered {
			answered = true
			p.answered.Add(1)
		}
		if _, werr := in.Write(buffer[:n]); werr != nil || err != nil {
			return
		}
	}
}

// startRealServer runs the server as root with the case's certificate and secret; the result reports
// whether it is still running.
func startRealServer(t *testing.T, binary string, pki *realPKI, tc realCase, echo netip.AddrPort) (string, func() bool) {
	t.Helper()
	listen := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), freePort(t)).String()
	cmd := exec.Command(binary, "server", "wss://"+listen, "--tls-certificate", pki.path(tc.cert, ".pem"),
		"--tls-private-key", pki.path(tc.cert, ".key"), "--restrict-to", echo.String())
	var output bytes.Buffer
	cmd.Env = []string{"HOME=/nonexistent", "LANG=C", "WSTUNNEL_RESTRICT_HTTP_UPGRADE_PATH_PREFIX=" + tc.secret}
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
		if t.Failed() {
			t.Logf("server output:\n%s", output.String())
		}
	})
	running := func() bool {
		select {
		case <-done:
			return false
		default:
			return true
		}
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if conn, err := net.Dial("tcp4", listen); err == nil {
			_ = conn.Close()
			return listen, running
		}
	}
	t.Fatal("server never listened")
	return "", nil
}

// echoes reports whether a datagram sent to local comes back within limit.
func echoes(t *testing.T, local netip.AddrPort, limit time.Duration) bool {
	t.Helper()
	conn, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(local))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	payload, buffer := []byte("egresslab tls probe"), make([]byte, 64)
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); {
		_, _ = conn.Write(payload)
		_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		if n, err := conn.Read(buffer); err == nil && bytes.Equal(buffer[:n], payload) {
			return true
		} else if err != nil {
			time.Sleep(100 * time.Millisecond)
		}
	}
	return false
}
