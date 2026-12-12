//go:build linux

package transport

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	testStoreVariable = "EGRESSLAB_TRANSPORT_TEST_STORE"
	testLabVariable   = "EGRESSLAB_TRANSPORT_TEST_LAB"
	testRelayVariable = "EGRESSLAB_TRANSPORT_TEST_RELAY"
	helperStart       = "helper-start"
	helperUncommitted = "helper-uncommitted"
	helperReserve     = "helper-reserve"
	helperReady       = "ready"
	childModeLeak     = "leak"
)

// leakToGrandchild hands a UDP socket to a grandchild that keeps the environment, tag included, then
// exits: the recorded process is gone while the slot's resources are not.
func leakToGrandchild() int {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		return 2
	}
	file, err := conn.(*net.UDPConn).File()
	self, selfErr := os.Executable()
	if errors.Join(err, selfErr) != nil {
		return 2
	}
	cmd := exec.Command(self)
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, childModeVariable+"=")
	}), childModeVariable+"="+childModeWait)
	cmd.ExtraFiles = []*os.File{file}
	if cmd.Start() != nil {
		return 2
	}
	return 0
}

func fileIdentity(path string) (FileIdentity, error) {
	info, err := os.Stat(path)
	if err != nil {
		return FileIdentity{}, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	return FileIdentity{Device: uint64(stat.Dev), Inode: stat.Ino}, nil
}

// managedFor stands in for newManagedProcess without setpriv: the child is the test binary itself, run as
// the test's own account, which other processes share.
func managedFor(target Executable, store processStore, owner Owner, mode string) *managedProcess {
	return &managedProcess{
		binding: Binding{owner: owner},
		store:   store,
		target:  target,
		command: func() (childCommand, error) { return testChildCommand(target.path, mode), nil },
		check:   checkExecutable,
		grace:   testStopGrace,
		scan:    slotScan{uid: uint32(os.Getuid()), gid: uint32(os.Getgid()), shared: true},
	}
}

func checkExecutable(_ context.Context, record ProcessRecord) error {
	view, err := inspectProcess(record.Process)
	if err != nil || view.state == zombieState || view.executable != record.Executable {
		return ErrChildIdentity
	}
	return nil
}

func testManaged(t *testing.T, store processStore, owner Owner, mode string) *managedProcess {
	t.Helper()
	self := selfExecutable(t)
	identity, err := fileIdentity(self)
	if err != nil {
		t.Fatal(err)
	}
	p := managedFor(Executable{path: self, identity: identity}, store, owner, mode)
	found, err := p.scan.find(slotPrefix(owner))
	closeSlotProcesses(found)
	if err != nil {
		t.Skip("a process of this uid cannot be read: the tag scan needs a uid only relays use")
	}
	t.Cleanup(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.child != nil {
			_ = p.child.process.Kill()
			<-p.child.done
		}
		ctx, cancel := context.WithTimeout(context.Background(), testWaitLimit)
		defer cancel()
		_ = p.scan.terminate(ctx, slotTag(p.owner()), 0)
	})
	return p
}

func adopted(t *testing.T, store processStore, owner Owner) *managedProcess {
	t.Helper()
	p := testManaged(t, store, owner, childModeWait)
	p.adopted = true
	return p
}

// testContext bounds every wait on a stop, so a host that never reaps fails the test instead of hanging.
func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// uniqueOwner gives each test its own slot and tag, so runs side by side never see each other's children.
func uniqueOwner(t *testing.T) Owner {
	t.Helper()
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	owner := testOwner()
	owner.LabNamespace = "egresslab-lab-" + hex.EncodeToString(raw)
	return owner
}

func requireObserved(t *testing.T, p *managedProcess, want ResourceState) {
	t.Helper()
	if got, err := p.Inspect(context.Background()); err != nil || got.State != want || got.Owner != p.owner() {
		t.Fatalf("observed %+v (%v), want %d", got, err, want)
	}
}

func liveChild(p *managedProcess) *child {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.child
}

// runTestHelper is the helper side of crashHelper: it starts, or half starts, a child, prints the
// child's PID and waits to be killed.
func runTestHelper(mode string) int {
	self, err := os.Executable()
	identity, idErr := fileIdentity(self)
	store, storeErr := openProcessStore(os.Getenv(testStoreVariable))
	if errors.Join(err, idErr, storeErr) != nil {
		return 2
	}
	owner, pid := testOwner(), 0
	owner.LabNamespace = os.Getenv(testLabVariable)
	p, err := testHelperProcess(Executable{path: self, identity: identity}, store, owner)
	switch {
	case err != nil:
	case mode == helperReserve:
		err = store.reserve(owner, identity)
	case mode == helperUncommitted:
		if err = store.reserve(owner, identity); err == nil {
			var c *child
			command, commandErr := p.command()
			if err = errors.Join(commandErr, tagCommand(command, owner)); err == nil {
				c, err = startChild(context.Background(), command)
			}
			if err == nil {
				pid = c.process.Pid
			}
		}
	default:
		if err = p.Start(context.Background()); err == nil {
			pid = p.child.process.Pid
		}
	}
	if err != nil {
		return 2
	}
	fmt.Println(helperReady, pid)
	time.Sleep(childLifetime)
	return 0
}

// testHelperProcess runs the child as the test binary itself, or, given testRelayVariable as
// "uid:gid:mode", through setpriv as that account, as a real helper does (for the live acceptance).
func testHelperProcess(target Executable, store processStore, owner Owner) (*managedProcess, error) {
	relay := strings.Split(os.Getenv(testRelayVariable), ":")
	if len(relay) != 3 {
		return managedFor(target, store, owner, childModeWait), nil
	}
	uid, uidErr := strconv.ParseUint(relay[0], 10, 32)
	gid, gidErr := strconv.ParseUint(relay[1], 10, 32)
	launcher, err := systemExecutablePolicy.verifySystemTool(testSetprivPaths[0])
	if err = errors.Join(uidErr, gidErr, err); err != nil {
		return nil, err
	}
	return newManagedProcess(Binding{owner: owner}, store, processSpec{
		launcher:    launcher,
		target:      target,
		credentials: childCredentials{uid: uint32(uid), gid: uint32(gid)},
		launch:      Launch{Allowed: []string{childModeVariable}, Values: map[string]string{childModeVariable: relay[2]}},
	})
}

// crashHelper kills such a helper with SIGKILL, so its child is reparented as after a real crash. The
// orphan is stopped through its descriptor when the test ends.
func crashHelper(t *testing.T, store processStore, owner Owner, mode string) ProcessIdentity {
	t.Helper()
	cmd := exec.Command(selfExecutable(t))
	cmd.Env = []string{childModeVariable + "=" + mode, testStoreVariable + "=" + store.dir,
		testLabVariable + "=" + owner.LabNamespace, childRaceExit}
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	line, readErr := bufio.NewReader(out).ReadString('\n')
	pid, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, helperReady)))
	var identity ProcessIdentity
	if pid > 0 {
		identity, err = captureProcess(pid)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if readErr != nil || err != nil || !strings.HasPrefix(line, helperReady) {
		t.Fatalf("helper: %q %v %v", line, readErr, err)
	}
	if pid > 0 {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), testWaitLimit)
			defer cancel()
			_ = stopRecorded(ctx, ProcessRecord{Process: identity}, 0)
		})
	}
	return identity
}

// requireGone waits for the reap: a stop ends a tagged orphan, and its new parent reaps it when it will.
func requireGone(t *testing.T, identity ProcessIdentity) {
	t.Helper()
	for deadline := time.Now().Add(testWaitLimit); time.Now().Before(deadline); time.Sleep(testPollInterval) {
		if errors.Is(processPresent(identity), errProcessGone) {
			return
		}
	}
	t.Fatal("process left")
}
