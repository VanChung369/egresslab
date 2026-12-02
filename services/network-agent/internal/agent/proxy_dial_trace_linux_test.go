//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/dialtrace"
)

// TestMain lets the test binary stand in for ip, setpriv and the dial worker when dialInNamespace
// runs it as "ip netns exec ...".
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "netns" && os.Args[2] == "exec" {
		os.Exit(fakeProxyDialWorker(os.Args[3:]))
	}

	os.Exit(m.Run())
}

// fakeProxyDialWorker behaves as the worker binary its base name selects: ok and refused connect for
// real; privileges and silent fail before any connect.
func fakeProxyDialWorker(args []string) int {
	i := slices.Index(args, "--")
	if i < 0 || len(args) != i+4 {
		return 2
	}

	mode, target := filepath.Base(args[i+1]), net.JoinHostPort(args[i+2], args[i+3])
	traced := dialtrace.WorkerTraced()

	if traced {
		fmt.Fprintln(os.Stderr, dialtrace.StartLine(dialtrace.Now()))
	}

	switch mode {
	case "privileges":
		fmt.Fprintln(os.Stderr, "unexpected dial privileges")
		return 1
	case "silent":
		return 1
	}

	start := dialtrace.Now()
	raw, err := net.Dial("tcp4", target)

	if traced {
		fmt.Fprintln(os.Stderr, dialtrace.ConnectLine(start, dialtrace.Now(), dialtrace.ConnectResult(err)))
	}

	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		fmt.Fprintln(os.Stderr, "destination refused")
		return 1
	case err != nil:
		fmt.Fprintln(os.Stderr, "destination unreachable")
		return 1
	}

	file, err := raw.(*net.TCPConn).File()
	if err != nil || syscall.Sendmsg(3, []byte{1}, syscall.UnixRights(int(file.Fd())), nil, 0) != nil {
		fmt.Fprintln(os.Stderr, "socket handoff failed")
		return 1
	}

	return 0
}

func TestProxyDialCommandUnchangedWithoutTrace(t *testing.T) {
	destination := netip.MustParseAddrPort("203.0.113.7:443")
	wantArgs := []string{"/usr/sbin/ip", "netns", "exec", "egresslab-lab-0123", "/usr/bin/setpriv", "--reuid=998",
		"--regid=997", "--clear-groups", "--inh-caps=-all", "--ambient-caps=-all", "--bounding-set=-all",
		"--no-new-privs", "--", proxyDialBinary, "203.0.113.7", "443"}
	wantEnv := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/nonexistent", "LANG=C", "LC_ALL=C"}

	for _, traced := range []bool{false, true} {
		cmd := proxyDialCommand(context.Background(), "/usr/sbin/ip", "/usr/bin/setpriv", proxyDialBinary,
			"egresslab-lab-0123", 998, 997, destination, traced)

		env := wantEnv
		if traced {
			env = append(slices.Clone(wantEnv), dialtrace.WorkerEnv)
		}

		if !slices.Equal(cmd.Args, wantArgs) || !slices.Equal(cmd.Env, env) || cmd.Dir != "/" ||
			cmd.WaitDelay != time.Second || cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
			t.Fatalf("traced %v: args %q env %q dir %q", traced, cmd.Args, cmd.Env, cmd.Dir)
		}
	}
}

func TestProxyDialFailureReasonWithTraceLines(t *testing.T) {
	lines := []string{"destination refused", "destination unreachable", "dial must not run as root",
		"dial must have no supplementary groups", "unexpected dial privileges",
		"incomplete dial privilege information", "cannot inspect dial privileges", "invalid dial arguments",
		"invalid dial destination", "socket handoff failed", "", "something else"}

	for _, line := range lines {
		for _, prefix := range []string{
			dialtrace.StartLine(1200) + "\n" + dialtrace.ConnectLine(1300, 4300, "timeout") + "\n",
			dialtrace.StartLine(1200) + "\n",
		} {
			trace := &dialtrace.Trace{SpawnStart: 1000, Exited: 9000}

			if got, want := proxyDialFailureReason(trace.TakeWorkerLines(prefix+line+"\n")), proxyDialFailureReason(line); got != want {
				t.Fatalf("%q after %q: %s, want %s", line, prefix, got, want)
			}
		}
	}
}

func listenAndHold(t *testing.T) netip.AddrPort {
	t.Helper()

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			t.Cleanup(func() { _ = conn.Close() })
		}
	}()

	return listener.Addr().(*net.TCPAddr).AddrPort()
}

func closedPort(t *testing.T) netip.AddrPort {
	t.Helper()

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	addr := listener.Addr().(*net.TCPAddr).AddrPort()
	_ = listener.Close()

	return addr
}

func TestTracedProxyDialKeepsItsResult(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	dial := func(traced bool, binary string, destination netip.AddrPort) (*net.TCPConn, *dialtrace.Trace, error) {
		ctx := context.Background()

		var trace *dialtrace.Trace
		if traced {
			trace = &dialtrace.Trace{}
			ctx = dialtrace.With(ctx, trace)
		}

		conn, err := dialInNamespace(ctx, self, "/usr/bin/setpriv", binary, "egresslab-lab-0123", 998, 998, destination)

		return conn, trace, err
	}

	t.Run("success", func(t *testing.T) {
		destination := listenAndHold(t)

		for _, traced := range []bool{false, true} {
			conn, trace, err := dial(traced, "/fake/ok", destination)
			if err != nil {
				t.Fatalf("traced %v: %v", traced, err)
			}

			if conn.RemoteAddr().(*net.TCPAddr).AddrPort() != destination {
				t.Fatalf("traced %v: wrong socket", traced)
			}

			_ = conn.Close()

			if !traced {
				continue
			}

			stamps := []int64{trace.SpawnStart, trace.WorkerStart, trace.ConnectStart, trace.ConnectEnd, trace.Received,
				trace.Exited}
			if trace.WorkerLines != "" || trace.ConnectResult != "ok" || trace.Spawned < trace.SpawnStart ||
				slices.Contains(stamps, 0) || !slices.IsSorted(stamps) {
				t.Fatalf("trace %+v", trace)
			}
		}
	})

	for name, c := range map[string]struct {
		binary, lines, result string
		destination           func(*testing.T) netip.AddrPort
	}{
		"refused":    {"/fake/ok", "", "refused", closedPort},
		"privileges": {"/fake/privileges", "partial", "", listenAndHold},
		"silent":     {"/fake/silent", "partial", "", listenAndHold},
	} {
		t.Run(name, func(t *testing.T) {
			destination := c.destination(t)

			_, _, plainErr := dial(false, c.binary, destination)
			_, trace, tracedErr := dial(true, c.binary, destination)

			if plainErr == nil || tracedErr == nil || !errors.Is(tracedErr, ErrProxyDialFailed) ||
				plainErr.Error() != tracedErr.Error() {
				t.Fatalf("untraced %v, traced %v", plainErr, tracedErr)
			}

			if trace.WorkerLines != c.lines || trace.ConnectResult != c.result {
				t.Fatalf("trace %+v", trace)
			}
		})
	}
}
