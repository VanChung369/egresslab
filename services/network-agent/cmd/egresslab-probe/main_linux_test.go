//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"syscall"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/agent"
)

func TestRequireProbePrivileges(t *testing.T) {
	// The test process itself is never fully dropped: it keeps a bounding set or runs as root.
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}

	if err := requireProbePrivileges(string(status)); err == nil {
		t.Fatal("an undropped process passed the privilege check")
	}
}

func TestParseWorkerProbeRequest(t *testing.T) {
	if request, err := parseWorkerProbeRequest(nil); err != nil || !request.legacy {
		t.Fatalf("legacy invocation refused: %+v %v", request, err)
	}

	for _, args := range [][]string{
		{"--source", "cloudflare_trace", "1.1.1.1"},
		{"--source", "ident_me", "9.9.9.9"},
	} {
		request, err := parseWorkerProbeRequest(args)
		if err != nil || request.legacy || request.sourceID != args[1] || request.destination.String() != args[2] {
			t.Fatalf("%v: %+v %v", args, request, err)
		}
	}

	for _, args := range [][]string{
		{""},
		{"--source"},
		{"--source", "ident_me"},
		{"--source", "unknown", "9.9.9.9"},
		{"--source", "IDENT_ME", "9.9.9.9"},
		{"--source", "ident_me", "4.ident.me"},
		{"--source", "ident_me", "9.9.9.9:443"},
		{"--source", "ident_me", "2001:db8::1"},
		{"--source", "ident_me", "::ffff:9.9.9.9"},
		{"--source", "ident_me", "9.9.9.9 "},
		{"--source", "ident_me", "009.9.9.9"},
		{"--source", "ident_me", "9.9.9.9", "--insecure"},
		{"--source=ident_me", "9.9.9.9"},
		{"--url", "https://example.com/"},
	} {
		if _, err := parseWorkerProbeRequest(args); err == nil {
			t.Fatalf("invalid worker arguments accepted: %q", args)
		}
	}
}

func TestInheritedNamespace(t *testing.T) {
	fd := strconv.Itoa(agent.EntryProbeNamespaceFD)
	source := []string{"--source", "ident_me", "9.9.9.9"}

	for _, args := range [][]string{nil, source} {
		if got, rest, err := inheritedNamespace(args); err != nil || got != -1 || !slices.Equal(rest, args) {
			t.Fatalf("%q: %d %q %v", args, got, rest, err)
		}
	}

	got, rest, err := inheritedNamespace(append([]string{agent.EntryProbeNamespaceFlag, fd}, source...))
	if err != nil || got != agent.EntryProbeNamespaceFD || !slices.Equal(rest, source) {
		t.Fatalf("entry probe: %d %q %v", got, rest, err)
	}

	for _, args := range [][]string{
		{agent.EntryProbeNamespaceFlag},
		{agent.EntryProbeNamespaceFlag, fd},
		append([]string{agent.EntryProbeNamespaceFlag, "4"}, source...),
		append([]string{agent.EntryProbeNamespaceFlag, "0" + fd}, source...),
		append([]string{agent.EntryProbeNamespaceFlag, " " + fd}, source...),
		append([]string{agent.EntryProbeNamespaceFlag, "-1"}, source...),
	} {
		if _, _, err := inheritedNamespace(args); err == nil {
			t.Fatalf("invalid namespace descriptor accepted: %q", args)
		}
	}

	for _, args := range [][]string{
		append([]string{agent.EntryProbeNamespaceFlag, fd, agent.EntryProbeNamespaceFlag, fd}, source...),
		append([]string{agent.EntryProbeNamespaceFlag + "=" + fd}, source...),
		append(slices.Clone(source), agent.EntryProbeNamespaceFlag, fd),
	} {
		_, rest, err := inheritedNamespace(args)
		if err == nil {
			_, err = parseWorkerProbeRequest(rest)
		}

		if err == nil {
			t.Fatalf("misplaced namespace descriptor accepted: %q", args)
		}
	}
}

func TestProbeFailure(t *testing.T) {
	if err := probeFailure(fmt.Errorf("%w: timeout", agent.ErrManagedProbeNoAnswer)); err.Error() != "HTTPS probe got no answer" {
		t.Fatalf("no answer: %v", err)
	}

	if err := probeFailure(errors.New("probe returned HTTP 503")); err.Error() != "HTTPS probe failed" {
		t.Fatalf("refused answer: %v", err)
	}
}

func TestCloseInheritedNamespace(t *testing.T) {
	file, err := os.Open(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	if closeInheritedNamespace(int(file.Fd())) == nil {
		t.Fatal("a regular file was taken for a namespace")
	}

	if _, err := file.Stat(); err != nil {
		t.Fatalf("refused descriptor was closed: %v", err)
	}

	namespace, err := os.Open("/proc/self/ns/net")
	if err != nil {
		t.Skipf("network namespace handle unavailable: %v", err)
	}

	fd, err := syscall.Dup(int(namespace.Fd()))
	_ = namespace.Close()
	if err != nil {
		t.Fatal(err)
	}

	if err := closeInheritedNamespace(fd); err != nil {
		syscall.Close(fd)
		t.Fatal(err)
	}

	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); !errors.Is(err, syscall.EBADF) {
		t.Fatalf("namespace descriptor still open: %v", err)
	}
}
