//go:build linux

package helperipc

import (
	"bytes"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/dialtrace"
)

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.Write(p)
}

func (l *lockedLog) traceLines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	var lines []string

	for line := range strings.SplitSeq(l.buf.String(), "\n") {
		if _, fields, ok := strings.Cut(line, "proxy dial trace: "); ok {
			lines = append(lines, fields)
		}
	}

	return lines
}

func captureLog(t *testing.T) *lockedLog {
	t.Helper()

	l := &lockedLog{}
	log.SetOutput(l)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	return l
}

func traceFields(t *testing.T, line string) map[string]string {
	t.Helper()

	fields := map[string]string{}

	for field := range strings.FieldsSeq(line) {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			t.Fatalf("malformed field %q", field)
		}

		fields[key] = value
	}

	return fields
}

func awaitTraceLines(t *testing.T, l *lockedLog, n int) []string {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		if lines := l.traceLines(); len(lines) >= n {
			return lines
		}

		if time.Now().After(deadline) {
			t.Fatalf("expected %d trace lines, got %q", n, l.traceLines())
		}

		time.Sleep(20 * time.Millisecond)
	}
}

func TestProxyDialTraceLogsEachRequestOnce(t *testing.T) {
	logs := captureLog(t)
	p := newMultiProxyFixtureTraced(t, true)

	echoOnce(t, p.openA(t), "traced stream")

	// A's namespace with B's destination: the fake dialer refuses it, as a failed dial would.
	_, ack, _ := p.tryOpen(p.capability(t, p.a, multiProxyDestinationB))
	if ack.OK || ack.Code != CodeRuntimeUnavailable {
		t.Fatalf("expected a failed dial: %+v", ack)
	}

	lines := awaitTraceLines(t, logs, 2)
	if len(lines) != 2 {
		t.Fatalf("one line per request expected: %q", lines)
	}

	ok, failed := traceFields(t, lines[0]), traceFields(t, lines[1])

	for _, f := range []map[string]string{ok, failed} {
		if f["profile"] != p.a.info.ProfileID || f["reached"] != "dialed" || f["inflight"] != "1" {
			t.Fatalf("fields %v", f)
		}

		// The dialer here is not the agent's: its stages stay empty.
		for _, key := range []string{"admit", "window_wait", "authorize", "dial", "total", "budget", "window_left"} {
			if f[key] == "-" || strings.HasPrefix(f[key], "-") {
				t.Fatalf("%s missing or negative in %v", key, f)
			}
		}

		if f["verify"] != "-" || f["connect"] != "-" || f["worker_lines"] != "-" {
			t.Fatalf("agent stages in %v", f)
		}
	}

	if ok["result"] != "ok" || failed["result"] != CodeRuntimeUnavailable || failed["seq"] == ok["seq"] {
		t.Fatalf("results %v and %v", ok, failed)
	}

	if ok["dest_port"] != strconv.Itoa(int(multiProxyDestinationA.Port())) ||
		failed["dest_port"] != strconv.Itoa(int(multiProxyDestinationB.Port())) {
		t.Fatalf("destination ports %v and %v", ok, failed)
	}

	for range 2 {
		if !<-p.dialTraced {
			t.Fatal("a dial's context had no trace")
		}
	}
}

func TestProxyDialTraceLogsARequestThatNeverDials(t *testing.T) {
	logs := captureLog(t)
	p := newMultiProxyFixtureTraced(t, true)

	capability := p.capability(t, p.a, multiProxyDestinationA)
	capability.Signature = capability.Signature[:len(capability.Signature)-4] + "AAAA"

	_, ack, _ := p.tryOpen(capability)
	if ack.OK || ack.Code != CodeAuthorizationDenied {
		t.Fatalf("expected a refusal: %+v", ack)
	}

	f := traceFields(t, awaitTraceLines(t, logs, 1)[0])
	// Its signature failed, so its port is not one it may use.
	if f["reached"] != "arrived" || f["result"] != ack.Code || f["dial"] != "-" || f["total"] == "-" ||
		f["dest_port"] != "0" {
		t.Fatalf("fields %v", f)
	}
}

// A capacity refusal comes after the capability check, so its port is logged: a per-port summary
// counts it.
func TestProxyDialTraceLogsThePortOfACapacityRefusal(t *testing.T) {
	logs := captureLog(t)
	p := newMultiProxyFixtureTraced(t, true)
	limit := p.f.labs.tunnelStates.slotLimit()

	for held := 0; ; held++ {
		if held > maxProxyStreams {
			t.Fatal("the profile's share never filled")
		}

		release, ok := p.f.labs.proxySlots.tryAcquire(p.a.info.ProfileID, limit)
		if !ok {
			break
		}
		defer release()
	}

	_, ack, _ := p.tryOpen(p.capability(t, p.a, multiProxyDestinationA))
	if ack.OK || ack.Code != CodeLabBusy {
		t.Fatalf("expected a capacity refusal: %+v", ack)
	}

	f := traceFields(t, awaitTraceLines(t, logs, 1)[0])
	if f["result"] != CodeLabBusy || f["reached"] != "arrived" ||
		f["dest_port"] != strconv.Itoa(int(multiProxyDestinationA.Port())) {
		t.Fatalf("fields %v", f)
	}
}

// A request refused before its shape is validated is logged without its profile.
func TestProxyDialTraceLogsNoUnvalidatedProfile(t *testing.T) {
	logs := captureLog(t)
	p := newMultiProxyFixtureTraced(t, true)

	capability := p.capability(t, p.a, multiProxyDestinationA)
	intent := capability.Claims.Intent

	conn, err := net.Dial("unix", p.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	req := Request{Version: Version + 1, Operation: intent.Operation, Intent: &intent, Capability: &capability}
	if err := WriteFrame(conn, req); err != nil {
		t.Fatal(err)
	}

	var ack ProxyStreamAck
	if err := ReadFrame(conn, &ack); err != nil || ack.OK || ack.Code != CodeInvalidRequest {
		t.Fatalf("expected an invalid request: %+v %v", ack, err)
	}

	f := traceFields(t, awaitTraceLines(t, logs, 1)[0])
	if f["profile"] != "-" || f["dest_port"] != "0" || f["result"] != CodeInvalidRequest || f["reached"] != "arrived" {
		t.Fatalf("fields %v", f)
	}
}

func TestTraceAnsweredLogsOnce(t *testing.T) {
	logs := captureLog(t)
	trace := &dialtrace.Trace{Arrived: dialtrace.Now()}

	traceAnswered(trace, nil, "ok")
	traceAnswered(trace, nil, CodeLabBusy)
	traceAnswered(nil, nil, "ok")

	awaitTraceLines(t, logs, 1)
	time.Sleep(200 * time.Millisecond)

	lines := logs.traceLines()
	if len(lines) != 1 || traceFields(t, lines[0])["result"] != "ok" {
		t.Fatalf("lines %q", lines)
	}
}

func TestProxyWithoutDialTraceLogsNoTrace(t *testing.T) {
	logs := captureLog(t)
	p := newMultiProxyFixture(t)

	echoOnce(t, p.openA(t), "untraced stream")

	if <-p.dialTraced {
		t.Fatal("an untraced dial carried a trace")
	}

	// Let the detached logger drain anything queued before checking.
	time.Sleep(200 * time.Millisecond)

	if lines := logs.traceLines(); len(lines) != 0 {
		t.Fatalf("trace lines without the trace: %q", lines)
	}
}

func TestProxyDialTraceRequiresProxyStreams(t *testing.T) {
	err := ServeWith(t.Context(), nil, 1000, ServerOptions{ProxyDialTrace: true})
	if err == nil || !strings.Contains(err.Error(), "requires proxy streams") {
		t.Fatalf("got %v", err)
	}
}
