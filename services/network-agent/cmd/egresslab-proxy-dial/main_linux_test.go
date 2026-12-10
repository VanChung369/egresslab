//go:build linux

package main

import (
	"bytes"
	"io"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"testing"
)

var (
	startLine   = regexp.MustCompile(`^dialtrace start [1-9][0-9]*\n$`)
	connectLine = regexp.MustCompile(`^dialtrace connect [1-9][0-9]* [1-9][0-9]* ok\n$`)
)

func runWorker(t *testing.T, traced bool, args ...string) (string, error) {
	t.Helper()

	if traced {
		t.Setenv("EGRESSLAB_DIAL_TRACE", "1")
	} else {
		t.Setenv("EGRESSLAB_DIAL_TRACE", "")
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	savedStderr, savedArgs := os.Stderr, os.Args
	os.Stderr, os.Args = w, append([]string{"egresslab-proxy-dial"}, args...)
	runErr := run()
	os.Stderr, os.Args = savedStderr, savedArgs
	_ = w.Close()

	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}

	return string(out), runErr
}

func TestTraceLinesOnlyWhenTraced(t *testing.T) {
	out, err := runWorker(t, false, "not-an-address")
	if out != "" || err == nil || err.Error() != "invalid dial arguments" {
		t.Fatalf("untraced: stderr %q, err %v", out, err)
	}

	out, err = runWorker(t, true, "not-an-address")
	if !startLine.MatchString(out) || err == nil || err.Error() != "invalid dial arguments" {
		t.Fatalf("traced: stderr %q, err %v", out, err)
	}
}

func TestConnectLineOnlyWhenTraced(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	target := netip.MustParseAddrPort(listener.Addr().String())

	for _, traced := range []bool{false, true} {
		var stderr bytes.Buffer

		conn, err := connect(target, traced, &stderr)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()

		if got := stderr.String(); traced && !connectLine.MatchString(got) || !traced && got != "" {
			t.Fatalf("traced %v: stderr %q", traced, got)
		}
	}
}

func TestTracedWorkerWithoutItsPrivilegesNeverConnects(t *testing.T) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}

	refused := checkPrivileges(string(status))
	if refused == nil {
		t.Skip("this process already has the worker's privileges; it would really dial")
	}

	out, err := runWorker(t, true, "1.1.1.1", "443")
	if !startLine.MatchString(out) || err == nil || err.Error() != refused.Error() || strings.Contains(out, "connect") {
		t.Fatalf("stderr %q, err %v", out, err)
	}
}

func TestDialRefusesASavedOrFilesystemRootID(t *testing.T) {
	status := func(uid string) string {
		return "Uid:\t" + uid + "\nGid:\t65534\t65534\t65534\t65534\nCapInh:\t0000000000000000\n" +
			"CapPrm:\t0000000000000000\nCapEff:\t0000000000000000\nCapBnd:\t0000000000000000\n" +
			"CapAmb:\t0000000000000000\nNoNewPrivs:\t1\n"
	}

	if err := checkStatus(status("65534\t65534\t65534\t65534")); err != nil {
		t.Fatal(err)
	}

	for _, uid := range []string{"65534\t65534\t0\t65534", "65534\t65534\t65534\t0", "65534\t65534\t65534"} {
		if checkStatus(status(uid)) == nil {
			t.Fatalf("Uid %q accepted", uid)
		}
	}
}
