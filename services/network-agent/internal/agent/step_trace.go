package agent

import (
	"context"
	"errors"
	"net/netip"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"
)

type stepTrace struct {
	Step     string
	Elapsed  time.Duration
	Deadline time.Duration
	Exit     int
	Err      error
}

var stepTracer atomic.Pointer[func(stepTrace)]

var errReadbackMismatch = errors.New("readback did not match")

func traceStep(ctx context.Context, step string, started time.Time, err error) {
	tracer := stepTracer.Load()
	if tracer == nil {
		return
	}

	trace := stepTrace{Step: step, Elapsed: time.Since(started), Err: err}
	if deadline, ok := ctx.Deadline(); ok {
		trace.Deadline = deadline.Sub(started)
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		trace.Exit = exitErr.ExitCode()
	}

	(*tracer)(trace)
}

func commandStep(name string, args []string) string {
	words := append(make([]string, 0, len(args)+1), name)
	for _, arg := range args {
		if _, err := netip.ParseAddr(arg); err == nil {
			arg = "<addr>"
		} else if _, err := netip.ParsePrefix(arg); err == nil {
			arg = "<prefix>"
		}
		words = append(words, arg)
	}

	return strings.Join(words, " ")
}
