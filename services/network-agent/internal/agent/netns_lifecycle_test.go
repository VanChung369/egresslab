package agent

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const sampleLabName = "egresslab-lab-0123456789abcdef"

type fakeNetNS struct {
	calls     [][]string
	present   map[string]bool
	failAdd   bool
	failPids  bool
	failDel   bool
	pidsOut   string
	existsErr error
}

func newFakeNetNS() *fakeNetNS {
	return &fakeNetNS{present: map[string]bool{}}
}

func (f *fakeNetNS) run(_ context.Context, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string(nil), args...))
	name := args[len(args)-1]

	switch args[1] {
	case "add":
		f.present[name] = true
		if f.failAdd {
			return nil, errors.New("signal: killed")
		}

	case "pids":
		if f.failPids || !f.present[name] {
			return nil, errors.New("no such namespace")
		}
		return []byte(f.pidsOut), nil

	case "delete":
		if !f.present[name] {
			return nil, errors.New("no such namespace")
		}
		delete(f.present, name)
		if f.failDel {
			return nil, errors.New("signal: killed")
		}
	}

	return nil, nil
}

func (f *fakeNetNS) exists(name string) (bool, error) {
	if f.existsErr != nil {
		return false, f.existsErr
	}

	return f.present[name], nil
}

func (f *fakeNetNS) manager() *NetNSLabManager {
	return newTestLabManager(f.run, func() (string, error) { return sampleLabName, nil }, f.exists)
}

func TestNetNSLabLifecycle(t *testing.T) {
	fake := newFakeNetNS()
	manager := fake.manager()

	name, err := manager.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if name != sampleLabName {
		t.Fatalf("unexpected name: %s", name)
	}

	if err := manager.Delete(context.Background(), name); err != nil {
		t.Fatal(err)
	}

	expected := [][]string{
		{"netns", "add", sampleLabName},
		{"netns", "pids", sampleLabName},
		{"netns", "delete", sampleLabName},
	}

	if !reflect.DeepEqual(fake.calls, expected) {
		t.Fatalf("unexpected commands: %#v", fake.calls)
	}
}

func TestNetNSLabRejectsForeignDeletion(t *testing.T) {
	fake := newFakeNetNS()

	if err := fake.manager().Delete(context.Background(), sampleLabName); err == nil {
		t.Fatal("expected deletion to be refused")
	}

	if len(fake.calls) != 0 {
		t.Fatal("external command was executed")
	}
}

func TestNetNSLabRejectsMalformedDeleteName(t *testing.T) {
	fake := newFakeNetNS()

	if err := fake.manager().Delete(context.Background(), "../default"); err == nil {
		t.Fatal("expected invalid name rejection")
	}

	if len(fake.calls) != 0 {
		t.Fatal("external command was executed")
	}
}

func TestNetNSLabValidatesGeneratedName(t *testing.T) {
	fake := newFakeNetNS()
	manager := newTestLabManager(fake.run, func() (string, error) { return "../default", nil }, fake.exists)

	if _, err := manager.Create(context.Background()); err == nil {
		t.Fatal("expected invalid name rejection")
	}

	if len(fake.calls) != 0 {
		t.Fatal("external command was executed")
	}
}

func TestNetNSLabRejectsRunningProcesses(t *testing.T) {
	fake := newFakeNetNS()
	fake.pidsOut = "123\n"
	manager := fake.manager()
	manager.abortClosingTCP = func(context.Context, string, netnsIdentity) error {
		t.Fatal("touched sockets while a process remained in the namespace")
		return nil
	}

	name, err := manager.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	err = manager.Delete(context.Background(), name)
	if !errors.Is(err, ErrNetNSBusy) || !strings.Contains(err.Error(), "has processes") {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := [][]string{
		{"netns", "add", sampleLabName},
		{"netns", "pids", sampleLabName},
	}

	if !reflect.DeepEqual(fake.calls, expected) {
		t.Fatalf("unexpected commands: %#v", fake.calls)
	}
}

func TestNetNSLabAbortsClosingTCPBeforeUnlink(t *testing.T) {
	fake := newFakeNetNS()
	m := fake.manager()
	ctx := context.Background()
	name, err := m.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := m.ids[name]
	m.abortClosingTCP = func(_ context.Context, namespace string, want netnsIdentity) error {
		if namespace != name || want != id || !fake.present[name] {
			t.Fatalf("TCP cleanup got namespace %q and identity %+v before unlink", namespace, want)
		}
		fake.calls = append(fake.calls, []string{"abort-closing-tcp", namespace})
		return errors.New("kernel did not support socket destruction")
	}
	if err := m.Delete(ctx, name); err != nil {
		t.Fatalf("kernel retirement proof still succeeds when the optional socket abort fails: %v", err)
	}
	if want := [][]string{
		{"netns", "add", name}, {"netns", "pids", name}, {"abort-closing-tcp", name}, {"netns", "delete", name},
	}; !reflect.DeepEqual(fake.calls, want) {
		t.Fatalf("unexpected deletion order: %v", fake.calls)
	}
}

func TestNetNSLabDoesNotClaimFailedCreation(t *testing.T) {
	fake := newFakeNetNS()
	manager := newTestLabManager(
		func(_ context.Context, args ...string) ([]byte, error) {
			fake.calls = append(fake.calls, args)
			return nil, errors.New("operation not permitted")
		},
		func() (string, error) { return sampleLabName, nil },
		fake.exists,
	)

	if _, err := manager.Create(context.Background()); err == nil {
		t.Fatal("expected creation error")
	}

	if err := manager.Delete(context.Background(), sampleLabName); err == nil {
		t.Fatal("failed creation must not grant ownership")
	}

	if len(fake.calls) != 1 {
		t.Fatalf("unexpected commands: %#v", fake.calls)
	}
}

func TestNetNSLabLeavesUncertainNamespaceAlone(t *testing.T) {
	fake := newFakeNetNS()
	fake.failAdd = true
	manager := fake.manager()

	_, err := manager.Create(context.Background())
	if !errors.Is(err, ErrNetNSStateUncertain) {
		t.Fatalf("expected uncertain state error, got %v", err)
	}

	if !strings.Contains(err.Error(), sampleLabName) {
		t.Errorf("error does not name the namespace: %v", err)
	}

	if !fake.present[sampleLabName] {
		t.Fatal("namespace with uncertain ownership was removed")
	}

	expected := [][]string{
		{"netns", "add", sampleLabName},
	}

	if !reflect.DeepEqual(fake.calls, expected) {
		t.Fatalf("unexpected commands: %#v", fake.calls)
	}

	if err := manager.Delete(context.Background(), sampleLabName); err == nil {
		t.Fatal("namespace with uncertain ownership must not be claimed")
	}
}

func TestNetNSLabRollsBackRecordedCreationAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := newFakeNetNS()
	m := fake.manager()
	m.run = func(ctx context.Context, args ...string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return fake.run(ctx, args...)
	}
	m.createNamed = func(ctx context.Context, name string, record func(netnsIdentity) error) (netnsIdentity, error) {
		id := *fakeIdentityOf(m).recorded(name)
		if err := record(id); err != nil {
			return id, err
		}
		fake.present[name] = true
		cancel()
		return id, ctx.Err()
	}
	if _, err := m.Create(ctx); !errors.Is(err, ErrNetNSCreateRolledBack) || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected a confirmed rollback on cancellation: %v", err)
	}
	if fake.present[sampleLabName] || len(m.owned) != 0 || len(m.ids) != 0 || len(m.retiring) != 0 {
		t.Fatal("failed creation left a namespace or ownership record")
	}
}

func TestNetNSLabRollbackPreservesReplacement(t *testing.T) {
	fake := newFakeNetNS()
	m := fake.manager()
	m.createNamed = func(_ context.Context, name string, record func(netnsIdentity) error) (netnsIdentity, error) {
		identity := fakeIdentityOf(m)
		id := *identity.recorded(name)
		if err := record(id); err != nil {
			return id, err
		}
		fake.present[name] = true
		identity.replace(name, true)
		return id, errors.New("published name verification failed")
	}
	if _, err := m.Create(context.Background()); !errors.Is(err, ErrNetNSStateUncertain) || errors.Is(err, ErrNetNSCreateRolledBack) {
		t.Fatalf("rollback with a replacement must remain uncertain: %v", err)
	}
	if !fake.present[sampleLabName] {
		t.Fatal("rollback removed a replacement namespace")
	}
	recovery := &LabRecovery{manager: m}
	if item, _ := recovery.classifyLocked(context.Background(), sampleLabName); item.State != LabStateRetiring {
		t.Fatalf("replacement appeared as an active lab: %+v", item)
	}
}

func TestNetNSLabRejectsLockWithoutMarkers(t *testing.T) {
	m := newFakeNetNS().manager()
	m.lockNames = func(context.Context, string) (func(), error) {
		t.Fatal("acquired the namespace lock without a marker directory")
		return nil, nil
	}
	if _, err := m.Create(context.Background()); !errors.Is(err, ErrNetNSStateUncertain) {
		t.Fatalf("namespace lock without markers: %v", err)
	}
}

func TestNetNSLabRefusesPreExistingName(t *testing.T) {
	fake := newFakeNetNS()
	fake.present[sampleLabName] = true
	manager := fake.manager()

	_, err := manager.Create(context.Background())
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(fake.calls) != 0 {
		t.Fatalf("unexpected commands: %#v", fake.calls)
	}

	if !fake.present[sampleLabName] {
		t.Fatal("pre-existing namespace was removed")
	}

	if err := manager.Delete(context.Background(), sampleLabName); err == nil {
		t.Fatal("pre-existing namespace must not be claimed")
	}
}

func TestNetNSLabStopsWhenPreCheckFails(t *testing.T) {
	fake := newFakeNetNS()
	fake.existsErr = errors.New("permission denied")

	_, err := fake.manager().Create(context.Background())
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(fake.calls) != 0 {
		t.Fatalf("unexpected commands: %#v", fake.calls)
	}
}

func TestNetNSLabReportsUnknownStateAfterFailedCreation(t *testing.T) {
	fake := newFakeNetNS()
	fake.failAdd = true
	run := func(ctx context.Context, args ...string) ([]byte, error) {
		fake.existsErr = errors.New("permission denied")
		return fake.run(ctx, args...)
	}
	manager := newTestLabManager(run, func() (string, error) { return sampleLabName, nil }, fake.exists)

	_, err := manager.Create(context.Background())
	if !errors.Is(err, ErrNetNSStateUncertain) || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(fake.calls) != 1 {
		t.Fatalf("unexpected commands: %#v", fake.calls)
	}

	if err := manager.Delete(context.Background(), sampleLabName); err == nil {
		t.Fatal("namespace with uncertain ownership must not be claimed")
	}
}

func TestNetNSLabRetainsOwnershipOnDeleteFailure(t *testing.T) {
	fake := newFakeNetNS()
	manager := fake.manager()

	name, err := manager.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	fake.failPids = true

	if err := manager.Delete(context.Background(), name); err == nil {
		t.Fatal("expected deletion error")
	}

	fake.failPids = false

	if err := manager.Delete(context.Background(), name); err != nil {
		t.Fatal(err)
	}
}

func TestNetNSLabForgetsNamespaceDeletedDespiteError(t *testing.T) {
	fake := newFakeNetNS()
	fake.failDel = true
	manager := fake.manager()

	name, err := manager.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if err := manager.Delete(context.Background(), name); err != nil {
		t.Fatalf("namespace is gone, delete should succeed: %v", err)
	}

	if err := manager.Delete(context.Background(), name); err == nil {
		t.Fatal("deleted namespace must not stay owned")
	}
}

func TestNetNSLabForgetsNamespaceRemovedExternally(t *testing.T) {
	fake := newFakeNetNS()
	manager := fake.manager()

	name, err := manager.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	delete(fake.present, name)

	if err := manager.Delete(context.Background(), name); err != nil {
		t.Fatalf("namespace is gone, delete should succeed: %v", err)
	}
}
