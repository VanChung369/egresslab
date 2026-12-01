package helperipc

import (
	"sync"
	"testing"
)

func TestTopologyAdmissionDrainsReaders(t *testing.T) {
	var admission topologyAdmission
	var coordinator sync.RWMutex

	if !admission.tryReader(&coordinator) {
		t.Fatal("first reader refused")
	}

	ticket, ok := admission.begin(false)
	if !ok {
		t.Fatal("writer refused")
	}

	if admission.tryReader(&coordinator) {
		t.Fatal("reader bypassed waiting writer")
	}

	if admission.tryWriter(&coordinator) {
		t.Fatal("another writer bypassed the waiting one")
	}

	if admission.tryAdmit(ticket, &coordinator) {
		t.Fatal("writer bypassed active reader")
	}

	coordinator.RUnlock()

	if admission.tryWriter(&coordinator) {
		t.Fatal("another writer took the drained coordinator first")
	}

	if !admission.tryAdmit(ticket, &coordinator) {
		t.Fatal("writer did not acquire drained coordinator")
	}

	if admission.tryAdmit(ticket, &coordinator) {
		t.Fatal("ticket admitted twice")
	}

	if admission.tryReader(&coordinator) {
		t.Fatal("reader bypassed writer")
	}

	coordinator.Unlock()
	admission.end(ticket)

	if !admission.tryReader(&coordinator) {
		t.Fatal("reader admission was not restored")
	}

	coordinator.RUnlock()

	if !admission.tryWriter(&coordinator) {
		t.Fatal("writer admission was not restored")
	}

	coordinator.Unlock()
}

func TestTopologyAdmissionTeardownPriority(t *testing.T) {
	var admission topologyAdmission
	var coordinator sync.RWMutex

	build, ok := admission.begin(false)
	if !ok {
		t.Fatal("build refused")
	}

	if _, ok := admission.begin(false); ok {
		t.Fatal("a second build queued")
	}

	teardown, ok := admission.begin(true)
	if !ok || teardown == build {
		t.Fatal("teardown did not supersede build")
	}

	admission.end(build)

	if !admission.owns(teardown) {
		t.Fatal("stale waiter removed teardown ticket")
	}

	if admission.tryAdmit(build, &coordinator) {
		t.Fatal("superseded writer admitted")
	}

	if _, ok := admission.begin(false); ok {
		t.Fatal("build displaced teardown")
	}

	if _, ok := admission.begin(true); ok {
		t.Fatal("teardown displaced a waiting teardown")
	}

	if !admission.tryAdmit(teardown, &coordinator) {
		t.Fatal("teardown refused")
	}

	if _, ok := admission.begin(true); ok {
		t.Fatal("running writer was preempted")
	}

	coordinator.Unlock()
	admission.end(teardown)

	if admission.owns(teardown) {
		t.Fatal("ended ticket still held")
	}
}

func TestTopologyAdmissionKeepsARunningBuild(t *testing.T) {
	var admission topologyAdmission
	var coordinator sync.RWMutex

	build, ok := admission.begin(false)
	if !ok || !admission.tryAdmit(build, &coordinator) {
		t.Fatal("build refused")
	}

	if _, ok := admission.begin(true); ok {
		t.Fatal("teardown preempted a running build")
	}

	if !admission.owns(build) {
		t.Fatal("running build lost its ticket")
	}

	coordinator.Unlock()
	admission.end(build)
}
