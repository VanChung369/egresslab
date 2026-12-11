package agent

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	recentRouteKernelSteps = 20
	slowRouteKernelStep    = time.Second
)

type routeKernelSteps struct {
	mu     sync.Mutex
	recent []stepTrace
	marked []stepTrace
}

func (s *routeKernelSteps) add(trace stepTrace) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if trace.Err != nil || trace.Elapsed >= slowRouteKernelStep {
		s.marked = append(s.marked, trace)
	}
	s.recent = append(s.recent, trace)
	if len(s.recent) > recentRouteKernelSteps {
		s.recent = s.recent[len(s.recent)-recentRouteKernelSteps:]
	}
}

func describeStep(trace stepTrace) string {
	result := "ok"
	if trace.Err != nil {
		result = trace.Err.Error()
	}
	return fmt.Sprintf("%s elapsed=%s deadline=%s exit=%d result=%s",
		trace.Step, trace.Elapsed.Round(time.Millisecond), trace.Deadline.Round(time.Millisecond), trace.Exit, result)
}

type vmState struct {
	at       time.Time
	cpu      []uint64
	loadavg  string
	pressure map[string]string
}

func readVMState() vmState {
	state := vmState{at: time.Now(), pressure: map[string]string{}}
	if data, err := os.ReadFile("/proc/stat"); err == nil {
		line, _, _ := strings.Cut(string(data), "\n")
		for _, field := range strings.Fields(line)[1:] {
			value, err := strconv.ParseUint(field, 10, 64)
			if err != nil {
				break
			}
			state.cpu = append(state.cpu, value)
		}
	}
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		state.loadavg = strings.Join(strings.Fields(string(data))[:3], " ")
	}
	for _, resource := range []string{"cpu", "io", "memory"} {
		if data, err := os.ReadFile("/proc/pressure/" + resource); err == nil {
			some, _, _ := strings.Cut(string(data), "\n")
			state.pressure[resource] = strings.TrimPrefix(some, "some ")
		}
	}
	return state
}

func describeVMState(before, after vmState) string {
	monotonic := after.at.Sub(before.at)
	wall := after.at.Round(0).Sub(before.at.Round(0))
	parts := []string{
		fmt.Sprintf("span=%s clock_step=%s", monotonic.Round(time.Millisecond), (wall - monotonic).Round(time.Millisecond)),
		fmt.Sprintf("loadavg before=%q after=%q", before.loadavg, after.loadavg),
	}
	if len(before.cpu) >= 8 && len(after.cpu) >= 8 {
		var total uint64
		delta := make([]uint64, 8)
		for i := range delta {
			delta[i] = after.cpu[i] - before.cpu[i]
			total += delta[i]
		}
		if total > 0 {
			percent := func(v uint64) string { return fmt.Sprintf("%.1f%%", 100*float64(v)/float64(total)) }
			parts = append(parts, fmt.Sprintf("cpu idle=%s iowait=%s steal=%s system=%s user=%s",
				percent(delta[3]), percent(delta[4]), percent(delta[7]), percent(delta[2]), percent(delta[0]+delta[1])))
		}
	}
	for _, resource := range []string{"cpu", "io", "memory"} {
		if line, ok := after.pressure[resource]; ok {
			parts = append(parts, fmt.Sprintf("psi %s %s", resource, line))
		}
	}
	return strings.Join(parts, "; ")
}

func recordRouteKernelSteps(t *testing.T) {
	t.Helper()
	steps := &routeKernelSteps{}
	tracer := steps.add
	if !stepTracer.CompareAndSwap(nil, &tracer) {
		t.Fatal("another step tracer is installed")
	}
	before := readVMState()
	t.Cleanup(func() {
		stepTracer.Store(nil)
		if !t.Failed() {
			return
		}
		after := readVMState()
		steps.mu.Lock()
		defer steps.mu.Unlock()
		for _, trace := range steps.marked {
			t.Logf("diagnostic step failed or slow: %s", describeStep(trace))
		}
		for _, trace := range steps.recent {
			t.Logf("diagnostic recent step: %s", describeStep(trace))
		}
		t.Logf("diagnostic vm: %s", describeVMState(before, after))
	})
}

func TestRouteKernelDiagnosticsDescribeTheVM(t *testing.T) {
	before := readVMState()
	if len(before.cpu) < 8 || before.loadavg == "" {
		t.Fatalf("cannot read /proc: %+v", before)
	}
	after := readVMState()
	after.at = before.at.Add(time.Second)
	got := describeVMState(before, after)
	for _, want := range []string{"span=1s", "clock_step=0s", "loadavg before="} {
		if !strings.Contains(got, want) {
			t.Fatalf("%q lacks %q", got, want)
		}
	}

	steps := &routeKernelSteps{}
	for i := range recentRouteKernelSteps + 5 {
		steps.add(stepTrace{Step: strconv.Itoa(i)})
	}
	steps.add(stepTrace{Step: "slow", Elapsed: slowRouteKernelStep})
	if len(steps.recent) != recentRouteKernelSteps || steps.recent[len(steps.recent)-1].Step != "slow" || len(steps.marked) != 1 {
		t.Fatalf("recent %d marked %d", len(steps.recent), len(steps.marked))
	}
}
