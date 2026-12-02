package dialtrace

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func spawned() *Trace {
	return &Trace{SpawnStart: 1000, Spawned: 1100, Exited: 9000}
}

func TestTakeWorkerLines(t *testing.T) {
	cases := map[string]struct {
		stderr, rest, lines, result string
		start, connectStart, end    int64
	}{
		"both lines, then a failure": {"dialtrace start 1200\ndialtrace connect 1300 4300 timeout\ndestination unreachable\n",
			"destination unreachable", "", "timeout", 1200, 1300, 4300},
		"a success":                 {"dialtrace start 1200\ndialtrace connect 1300 1400 ok\n", "", "", "ok", 1200, 1300, 1400},
		"killed during the connect": {"dialtrace start 1200\n", "", "partial", "", 1200, 0, 0},
		"a privilege failure":       {"dialtrace start 1200\nunexpected dial privileges\n", "unexpected dial privileges", "partial", "", 1200, 0, 0},
		"no lines":                  {"destination refused\n", "destination refused", "missing", "", 0, 0, 0},
		"empty":                     {"", "", "missing", "", 0, 0, 0},
		"start before the spawn":    {"dialtrace start 900\ndialtrace connect 1300 1400 ok\n", "", "dropped", "", 0, 0, 0},
		"connect after the exit":    {"dialtrace start 1200\ndialtrace connect 1300 9100 ok\n", "", "dropped", "", 0, 0, 0},
		"connect before the start":  {"dialtrace start 1200\ndialtrace connect 1100 1400 ok\n", "", "dropped", "", 0, 0, 0},
		"connect ends before it starts": {"dialtrace start 1200\ndialtrace connect 1400 1300 ok\n", "", "dropped", "", 0, 0,
			0},
		"connect first": {"dialtrace connect 1300 1400 ok\ndialtrace start 1200\n",
			"dialtrace connect 1300 1400 ok\ndialtrace start 1200", "missing", "", 0, 0, 0},
		"unknown result": {"dialtrace start 1200\ndialtrace connect 1300 1400 slow\ndestination unreachable",
			"dialtrace connect 1300 1400 slow\ndestination unreachable", "partial", "", 1200, 0, 0},
		"signed stamp": {"dialtrace start -5\ndestination unreachable", "dialtrace start -5\ndestination unreachable",
			"missing", "", 0, 0, 0},
		"zero stamp": {"dialtrace start 0\n", "dialtrace start 0", "missing", "", 0, 0, 0},
		"plus sign":  {"dialtrace start +1200\n", "dialtrace start +1200", "missing", "", 0, 0, 0},
		"too long": {"dialtrace start 12345678901234567890\n", "dialtrace start 12345678901234567890", "missing", "", 0,
			0, 0},
		"extra field": {"dialtrace start 1200\ndialtrace connect 1300 1400 ok x\n", "dialtrace connect 1300 1400 ok x",
			"partial", "", 1200, 0, 0},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			trace := spawned()

			if rest := trace.TakeWorkerLines(c.stderr); rest != c.rest {
				t.Fatalf("rest %q, want %q", rest, c.rest)
			}

			if trace.WorkerLines != c.lines || trace.ConnectResult != c.result || trace.WorkerStart != c.start ||
				trace.ConnectStart != c.connectStart || trace.ConnectEnd != c.end {
				t.Fatalf("got %+v", trace)
			}
		})
	}
}

func TestTakeWorkerLinesNeedsTheHelperStamps(t *testing.T) {
	for name, trace := range map[string]*Trace{"no spawn": {Exited: 9000}, "no exit": {SpawnStart: 1000}} {
		t.Run(name, func(t *testing.T) {
			trace.TakeWorkerLines("dialtrace start 1200\ndialtrace connect 1300 1400 ok\n")

			if trace.WorkerLines != "dropped" || trace.WorkerStart != 0 || trace.ConnectStart != 0 {
				t.Fatalf("got %+v", trace)
			}
		})
	}
}

func TestWorkerLinesRoundTrip(t *testing.T) {
	trace := spawned()
	stderr := StartLine(1200) + "\n" + ConnectLine(1300, 4300, ConnectResult(nil)) + "\n"

	if rest := trace.TakeWorkerLines(stderr); rest != "" || trace.ConnectResult != "ok" || trace.ConnectEnd != 4300 {
		t.Fatalf("rest %q, trace %+v", rest, trace)
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestConnectResult(t *testing.T) {
	op := func(err error) error {
		return &net.OpError{Op: "dial", Net: "tcp4", Err: &os.SyscallError{Syscall: "connect", Err: err}}
	}

	cases := map[string]struct {
		err  error
		want string
	}{
		"ok":               {nil, "ok"},
		"refused":          {op(syscall.ECONNREFUSED), "refused"},
		"dial timeout":     {&net.OpError{Op: "dial", Net: "tcp4", Err: timeoutError{}}, "timeout"},
		"kernel timeout":   {op(syscall.ETIMEDOUT), "timeout"},
		"host unreachable": {op(syscall.EHOSTUNREACH), "unreachable"},
		"net unreachable":  {op(syscall.ENETUNREACH), "unreachable"},
		"other":            {op(syscall.EACCES), "other"},
		"plain":            {errors.New("192.0.2.1:443: failed"), "other"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := ConnectResult(c.err); got != c.want {
				t.Fatalf("%s, want %s", got, c.want)
			}
		})
	}
}

func TestConnectResultForARealDialTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()

	<-ctx.Done()

	var dialer net.Dialer

	_, err := dialer.DialContext(ctx, "tcp4", "192.0.2.1:443")
	if got := ConnectResult(err); got != "timeout" {
		t.Fatalf("%s for %v", got, err)
	}
}

func TestContext(t *testing.T) {
	ctx := context.Background()

	if With(ctx, nil) != ctx || From(ctx) != nil {
		t.Fatal("a nil trace must leave the context alone")
	}

	trace := &Trace{}
	if From(With(ctx, trace)) != trace {
		t.Fatal("the trace did not come back")
	}
}

func TestReached(t *testing.T) {
	for want, trace := range map[string]Trace{
		"arrived": {Arrived: 1},
		"queued":  {Arrived: 1, Queued: 2},
		"taken":   {Arrived: 1, Queued: 2, Taken: 3},
		"dialed":  {Arrived: 1, Queued: 2, Taken: 3, DialStart: 4},
	} {
		if got := trace.Reached(); got != want {
			t.Fatalf("%s, want %s", got, want)
		}
	}
}

func TestLine(t *testing.T) {
	ms := int64(time.Millisecond)
	full := Trace{
		Arrived: 1 * ms, Queued: 3 * ms, DestinationPort: 11451, Taken: 503 * ms, WindowLeft: 7500 * time.Millisecond,
		DialStart: 504 * ms, DialBudget: 6 * time.Second, InFlight: 24, Verified: 505 * ms, SpawnStart: 505 * ms,
		Spawned: 508 * ms, WorkerStart: 530 * ms, ConnectStart: 532 * ms, ConnectEnd: 1564 * ms, ConnectResult: "ok",
		Received: 1565 * ms, Exited: 1567 * ms, DialEnd: 1568 * ms, Answered: 1568*ms + ms/2, Result: "ok",
	}

	want := "seq=7 profile=profile_0123456789abcdef dest_port=11451 result=ok reached=dialed admit=2.0 window_wait=500.0 " +
		"authorize=1.0 verify=1.0 spawn=3.0 exec=22.0 init=2.0 connect=1032.0 connect_result=ok handoff=1.0 " +
		"exit=2.0 dial=1064.0 ack=0.5 total=1567.5 budget=6000.0 window_left=7500.0 inflight=24 worker_lines=ok"

	if got := full.Line(7, "profile_0123456789abcdef"); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}

	refused := Trace{Arrived: 1 * ms, Answered: 2 * ms, Result: "LAB_BUSY"}

	want = "seq=8 profile=- dest_port=0 result=LAB_BUSY reached=arrived admit=- window_wait=- authorize=- verify=- spawn=- " +
		"exec=- init=- connect=- connect_result=- handoff=- exit=- dial=- ack=- total=1.0 budget=- window_left=- " +
		"inflight=0 worker_lines=-"

	if got := refused.Line(8, "-"); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}

	partial := Trace{SpawnStart: 1, Spawned: 2, WorkerLines: "missing"}
	if got := partial.Line(9, "-"); !strings.HasSuffix(got, "worker_lines=missing") {
		t.Fatalf("got %s", got)
	}

	notStarted := Trace{DialStart: 1, SpawnStart: 2}
	if got := notStarted.Line(10, "-"); !strings.HasSuffix(got, "worker_lines=-") {
		t.Fatalf("got %s", got)
	}
}

func TestLineHasNoFreeText(t *testing.T) {
	// Only the profile, which the caller checked, and the result code are strings from outside.
	trace := Trace{ConnectResult: "timeout", Result: "RUNTIME_UNAVAILABLE"}
	line := trace.Line(1, "-")

	for field := range strings.FieldsSeq(line) {
		key, value, ok := strings.Cut(field, "=")
		if !ok || key == "" || value == "" {
			t.Fatalf("malformed field %q in %s", field, line)
		}
	}

	if strings.Count(line, "=") != 23 {
		t.Fatalf("expected 23 fields: %s", fmt.Sprint(line))
	}
}
