// Package dialtrace times one proxy stream request across the helper and its unprivileged dial
// worker, for the helper's opt-in -trace-proxy-dial diagnostics. Stamps are CLOCK_MONOTONIC
// nanoseconds (Now), which the helper and the worker read from the same kernel clock; the wall
// clock, which steps in WSL, is never used. A trace carries stage stamps and fixed words only, never
// an address. Tracing changes no timeout, capacity or failure code.
package dialtrace

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const workerEnvName = "EGRESSLAB_DIAL_TRACE"

// WorkerEnv, in the worker's environment, makes it write its trace lines to stderr ahead of any
// failure line.
const WorkerEnv = workerEnvName + "=1"

// Trace is one request's stages; a zero stamp means the stage was not reached. The request's
// goroutine writes Arrived, Queued, Answered and Result, the keeper's goroutines the rest before
// they hand the admission back, so the request reads them all after its answer.
type Trace struct {
	// Set once the capability was checked for the intent: 0 for a request refused before that.
	DestinationPort uint16

	Arrived int64
	Queued  int64 // on the plane's queue
	Taken   int64 // claimed by the keeper inside a traffic window

	WindowLeft time.Duration // the window's time left when taken
	DialBudget time.Duration // the helper's deadline for the dial when it started; the agent caps it at 4 s
	InFlight   int           // traced dials running when this one started, itself included

	DialStart  int64
	Verified   int64 // worker binary checked
	SpawnStart int64
	Spawned    int64 // cmd.Start returned: ip forked and executed

	// From the worker, kept only in order and inside SpawnStart..Exited.
	WorkerStart   int64 // its main started: after ip netns exec, setpriv and its runtime start
	ConnectStart  int64
	ConnectEnd    int64
	ConnectResult string
	WorkerLines   string // "", or "missing", "partial" or "dropped"

	Received int64 // the socket handoff returned, with a socket or not
	Exited   int64 // cmd.Wait returned
	DialEnd  int64
	Answered int64 // the ack was written, or the request ended without one
	Result   string
}

type contextKey struct{}

// With carries t to the dialer; a nil t leaves ctx as it is.
func With(ctx context.Context, t *Trace) context.Context {
	if t == nil {
		return ctx
	}

	return context.WithValue(ctx, contextKey{}, t)
}

// From returns the trace With attached, or nil.
func From(ctx context.Context) *Trace {
	t, _ := ctx.Value(contextKey{}).(*Trace)
	return t
}

// WorkerTraced reports whether the worker was asked for its trace lines.
func WorkerTraced() bool {
	return os.Getenv(workerEnvName) == "1"
}

// StartLine is the worker's first line; ConnectLine follows its connect attempt.
func StartLine(at int64) string {
	return "dialtrace start " + strconv.FormatInt(at, 10)
}

func ConnectLine(start, end int64, result string) string {
	return fmt.Sprintf("dialtrace connect %d %d %s", start, end, result)
}

var connectResults = map[string]bool{"ok": true, "refused": true, "timeout": true, "unreachable": true, "other": true}

// ConnectResult names a connect error by kind only: its text carries the destination.
func ConnectResult(err error) string {
	var netErr net.Error

	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "unreachable"
	default:
		return "other"
	}
}

func parseStamp(s string) (int64, bool) {
	if s == "" || len(s) > 19 || strings.TrimLeft(s, "0123456789") != "" {
		return 0, false
	}

	v, err := strconv.ParseInt(s, 10, 64)

	return v, err == nil && v > 0
}

// TakeWorkerLines records the worker's leading trace lines from its stderr and returns the rest,
// for the fixed failure mapping. Only well-formed lines in their order are taken: anything else
// stays in the rest, where it maps to no known failure. Stamps out of order or outside
// SpawnStart..Exited are dropped. Call it after cmd.Wait, with Exited set.
func (t *Trace) TakeWorkerLines(stderr string) string {
	rest := strings.TrimSpace(stderr)
	start, connectStart, connectEnd := int64(0), int64(0), int64(0)
	result := ""

	if line, after, _ := strings.Cut(rest, "\n"); strings.HasPrefix(line, "dialtrace start ") {
		if v, ok := parseStamp(strings.TrimPrefix(line, "dialtrace start ")); ok {
			start, rest = v, strings.TrimSpace(after)
		}
	}

	if line, after, _ := strings.Cut(rest, "\n"); start != 0 && strings.HasPrefix(line, "dialtrace connect ") {
		fields := strings.Fields(strings.TrimPrefix(line, "dialtrace connect "))
		if len(fields) == 3 && connectResults[fields[2]] {
			a, okA := parseStamp(fields[0])
			b, okB := parseStamp(fields[1])

			if okA && okB {
				connectStart, connectEnd, result, rest = a, b, fields[2], strings.TrimSpace(after)
			}
		}
	}

	switch {
	case start == 0:
		t.WorkerLines = "missing"
		return rest
	case t.SpawnStart == 0 || t.Exited == 0 || start < t.SpawnStart || start > t.Exited ||
		(connectStart != 0 && (connectStart < start || connectEnd < connectStart || connectEnd > t.Exited)):
		t.WorkerLines = "dropped"
		return rest
	}

	t.WorkerStart = start

	if connectStart == 0 {
		t.WorkerLines = "partial"
		return rest
	}

	t.ConnectStart, t.ConnectEnd, t.ConnectResult = connectStart, connectEnd, result

	return rest
}

// Reached names the furthest stage before the answer.
func (t *Trace) Reached() string {
	switch {
	case t.DialStart != 0:
		return "dialed"
	case t.Taken != 0:
		return "taken"
	case t.Queued != 0:
		return "queued"
	default:
		return "arrived"
	}
}

func span(from, to int64) string {
	if from == 0 || to == 0 {
		return "-"
	}

	return strconv.FormatFloat(float64(to-from)/1e6, 'f', 1, 64)
}

func duration(d time.Duration, set bool) string {
	if !set {
		return "-"
	}

	return strconv.FormatFloat(float64(d)/1e6, 'f', 1, 64)
}

// Line is the log line's fields after "proxy dial trace: ", spans in milliseconds ("-" when a stage
// is missing):
//
//	admit        arrival to the plane's queue (checks, slots, capability, a new plane's lock)
//	window_wait  the queue to the keeper taking it inside a traffic window
//	authorize    taken to the dial's start
//	verify       the worker binary's check
//	spawn        cmd.Start: forking and executing ip
//	exec         Start's return to the worker's main (ip netns exec, setpriv, its runtime start)
//	init         the worker's main to its connect (arguments, privilege check)
//	connect      the worker's TCP connect, ended by connect_result
//	handoff      the connect's end to the helper holding the socket (or the handoff failing)
//	exit         the handoff to the worker's exit being collected
//	dial         the dialer's whole call; ack, the dial's end to the answer; total, arrival to it
func (t *Trace) Line(seq uint64, profile string) string {
	connectResult := t.ConnectResult
	if connectResult == "" {
		connectResult = "-"
	}

	worker := t.WorkerLines
	if worker == "" {
		worker = "ok"
	}

	// No worker ran: cmd.Start never returned, or failed.
	if t.Spawned == 0 {
		worker = "-"
	}

	return fmt.Sprintf("seq=%d profile=%s dest_port=%d result=%s reached=%s admit=%s window_wait=%s authorize=%s verify=%s "+
		"spawn=%s exec=%s init=%s connect=%s connect_result=%s handoff=%s exit=%s dial=%s ack=%s total=%s "+
		"budget=%s window_left=%s inflight=%d worker_lines=%s",
		seq, profile, t.DestinationPort, t.Result, t.Reached(), span(t.Arrived, t.Queued), span(t.Queued, t.Taken),
		span(t.Taken, t.DialStart), span(t.DialStart, t.Verified), span(t.SpawnStart, t.Spawned),
		span(t.Spawned, t.WorkerStart), span(t.WorkerStart, t.ConnectStart), span(t.ConnectStart, t.ConnectEnd),
		connectResult, span(t.ConnectEnd, t.Received), span(t.Received, t.Exited), span(t.DialStart, t.DialEnd),
		span(t.DialEnd, t.Answered), span(t.Arrived, t.Answered), duration(t.DialBudget, t.DialStart != 0),
		duration(t.WindowLeft, t.Taken != 0), t.InFlight, worker)
}
