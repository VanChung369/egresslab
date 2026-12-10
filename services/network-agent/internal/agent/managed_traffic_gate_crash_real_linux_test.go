//go:build linux

package agent

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const (
	gateOpenerChildEnv = "EGRESSLAB_TEST_GATE_OPENER_CHILD"
	gateOpenerUID      = 1001
)

// The child seals a lab, opens its traffic gate and never closes it: the parent kills it inside the run.
func TestTrafficGateOpenerChild(t *testing.T) {
	if os.Getenv(gateOpenerChildEnv) != "1" {
		t.Skip("child process only")
	}
	requireDisposableKernel(t)

	ctx := context.Background()

	sealed, err := NewSealedLabBackend()
	if err != nil {
		t.Fatal(err)
	}

	namespace, err := sealed.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("lab", namespace)

	if err := sealed.Seal(ctx, namespace); err != nil {
		t.Fatal(err)
	}

	sealed.manager.mu.Lock()

	err = sealed.firewall.withTrafficGateLocked(ctx, namespace, gateOpenerUID, time.Now().Add(time.Minute),
		func(context.Context) error {
			fmt.Println("open")
			time.Sleep(time.Hour)
			return nil
		})
	t.Fatalf("the gate closed before the kill: %v", err)
}

// A helper killed with its gate open leaves the permits behind, but the kernel expires the gate's
// element within its timeout, with no process to close it. Like the other real-kernel tests, only in a
// disposable VM with no helper or lab: its cleanup deletes orphan labs.
func TestTrafficGateExpiresAfterItsOpenerIsKilledRealKernel(t *testing.T) {
	requireDisposableKernel(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	sealed, err := NewSealedLabBackend()
	if err != nil {
		t.Fatal(err)
	}

	if err := sealed.Preflight(ctx); err != nil {
		t.Fatalf("VM must start clean: %v", err)
	}

	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()

		if _, err := sealed.recovery.Clean(cleanupCtx); err != nil {
			t.Errorf("orphan cleanup: %v", err)
		}

		if items, err := sealed.recovery.Scan(cleanupCtx); err != nil || len(items) != 0 {
			t.Errorf("kernel resources remain after test: %+v %v", items, err)
		}
	})

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	child := exec.Command(executable, "-test.run=^TestTrafficGateOpenerChild$")
	child.Env = append(os.Environ(), gateOpenerChildEnv+"=1")
	child.Stderr = os.Stderr

	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	var namespace string
	opened := false
	lines := bufio.NewScanner(stdout)

	for !opened && lines.Scan() {
		if name, ok := strings.CutPrefix(lines.Text(), "lab "); ok {
			namespace = name
		}
		opened = lines.Text() == "open"
	}

	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	killedAt := time.Now()
	_ = child.Wait()

	if !opened || !labNamePattern.MatchString(namespace) {
		t.Fatalf("the child never opened a gate (lab %q)", namespace)
	}

	read := func() []byte {
		sealed.manager.mu.Lock()
		defer sealed.manager.mu.Unlock()

		data, err := sealed.firewall.readRulesetLocked(ctx, namespace)
		if err != nil {
			t.Fatal(err)
		}

		return data
	}

	if _, err := verifyTrafficGatePolicy(read(), gateOpenerUID, true); err != nil {
		t.Fatalf("no open gate right after the kill: %v", err)
	}

	for {
		data := read()

		if _, err := verifyTrafficGatePolicy(data, gateOpenerUID, true); err != nil {
			if _, err := verifyTrafficGatePolicy(data, gateOpenerUID, false); err != nil {
				t.Fatalf("the gate changed other than by expiring: %v", err)
			}
			break
		}

		if time.Since(killedAt) > trafficGateTTL+time.Second {
			t.Fatalf("the gate was still open %s after its opener was killed", time.Since(killedAt))
		}

		time.Sleep(100 * time.Millisecond)
	}

	t.Logf("the gate expired %s after its opener was killed (timeout %s)", time.Since(killedAt).Round(10*time.Millisecond),
		trafficGateTTL)
}
