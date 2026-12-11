package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestTraceStepRecordsCommandTiming(t *testing.T) {
	var got []stepTrace
	tracer := func(trace stepTrace) { got = append(got, trace) }
	stepTracer.Store(&tracer)
	t.Cleanup(func() { stepTracer.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$", "-test.bogus-flag")
	started := time.Now()
	err := cmd.Run()
	traceStep(ctx, commandStep("ip", []string{"-n", "egl-lab", "route", "get", "192.0.2.7", "10.0.0.0/8"}), started, err)
	traceStep(context.Background(), "readback route selection", time.Now(), errReadbackMismatch)

	if len(got) != 2 {
		t.Fatalf("want 2 steps, got %d", len(got))
	}
	if got[0].Step != "ip -n egl-lab route get <addr> <prefix>" {
		t.Fatalf("step %q", got[0].Step)
	}
	if got[0].Exit == 0 || got[0].Err == nil || got[0].Deadline <= 0 || got[0].Deadline > time.Minute || got[0].Elapsed <= 0 {
		t.Fatalf("command step %+v", got[0])
	}
	if !errors.Is(got[1].Err, errReadbackMismatch) || got[1].Deadline != 0 || got[1].Exit != 0 {
		t.Fatalf("readback step %+v", got[1])
	}
}

func TestTraceStepWithoutTracerDoesNothing(t *testing.T) {
	stepTracer.Store(nil)
	traceStep(context.Background(), "process inventory", time.Now(), errors.New("unavailable"))
}
