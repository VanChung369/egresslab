package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestNamespaceTrafficLockIndependent(t *testing.T) {
	var m NetNSLabManager

	a, ok := m.tryLockTrafficNamespace(registryNSA)
	if !ok {
		t.Fatal("A refused")
	}
	defer a()

	if _, ok := m.tryLockTrafficNamespace(registryNSA); ok {
		t.Fatal("the same namespace acquired twice")
	}

	b, ok := m.tryLockTrafficNamespace(registryNSB)
	if !ok {
		t.Fatal("B blocked by A")
	}
	defer b()

	if m.mu.TryLock() {
		m.mu.Unlock()
		t.Fatal("a topology writer bypassed the windows")
	}

	a()

	if m.mu.TryLock() {
		m.mu.Unlock()
		t.Fatal("a topology writer bypassed B")
	}

	b()

	if !m.mu.TryLock() {
		t.Fatal("topology lock leaked")
	}

	m.mu.Unlock()
}

func TestNamespaceTrafficLockWriterBusy(t *testing.T) {
	var m NetNSLabManager

	m.mu.Lock()
	release, ok := m.tryLockTrafficNamespace(registryNSA)
	m.mu.Unlock()

	if ok || release != nil {
		t.Fatal("a window bypassed the topology writer")
	}

	release, ok = m.tryLockTrafficNamespace(registryNSA)
	if !ok {
		t.Fatal("a failed acquisition leaked its namespace")
	}

	release()
}

func TestNamespaceTrafficLockStaleRelease(t *testing.T) {
	var m NetNSLabManager

	old, ok := m.tryLockTrafficNamespace(registryNSA)
	if !ok {
		t.Fatal("first acquisition refused")
	}

	old()

	next, ok := m.tryLockTrafficNamespace(registryNSA)
	if !ok {
		t.Fatal("replacement refused")
	}
	defer next()

	old()

	if _, ok := m.tryLockTrafficNamespace(registryNSA); ok {
		t.Fatal("a stale release removed the replacement")
	}
}

func TestNamespaceProbeLockCancellation(t *testing.T) {
	var m NetNSLabManager

	release, ok := m.tryLockTrafficNamespace(registryNSA)
	if !ok {
		t.Fatal("traffic guard refused")
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if unlock, err := m.lockProbeNamespace(ctx, registryNSA); unlock != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("busy probe acquisition: %v", err)
	}

	cancelled, stop := context.WithCancel(context.Background())
	stop()

	if unlock, err := m.lockProbeNamespace(cancelled, registryNSB); unlock != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled probe acquisition: %v", err)
	}

	other, err := m.lockProbeNamespace(context.Background(), registryNSB)
	if err != nil {
		t.Fatal(err)
	}

	other()
	release()

	next, err := m.lockProbeNamespace(context.Background(), registryNSA)
	if err != nil {
		t.Fatal("a cancelled probe leaked the guard")
	}

	next()
}
