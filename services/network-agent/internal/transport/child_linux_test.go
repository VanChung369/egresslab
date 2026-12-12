//go:build linux

package transport

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	childModeVariable   = "EGRESSLAB_TRANSPORT_TEST_CHILD"
	childModeWait       = "wait"
	childModeIgnoreTerm = "ignore-term"
	childModeExit       = "exit"
	childLifetime       = time.Minute
	testStopGrace       = 100 * time.Millisecond
	testWaitLimit       = 5 * time.Second
	testPollInterval    = 5 * time.Millisecond
	ignoredSignalsKey   = "SigIgn:"
	childSecretPath     = "/nonexistent/secret-in-path"
	// A race-built child otherwise sleeps a second before it exits.
	childRaceExit = "GORACE=atexit_sleep_ms=0"
)

func TestMain(m *testing.M) {
	switch mode := os.Getenv(childModeVariable); mode {
	case helperStart, helperUncommitted, helperReserve:
		os.Exit(runTestHelper(mode))
	case childModeLeak:
		os.Exit(leakToGrandchild())
	case childModeWait:
		time.Sleep(childLifetime)
		os.Exit(0)
	case childModeIgnoreTerm:
		signal.Ignore(syscall.SIGTERM)
		time.Sleep(childLifetime)
		os.Exit(0)
	case childModeExit:
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func selfExecutable(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// testChildCommand stands in for newChildCommand: it runs the test binary itself, without setpriv.
func testChildCommand(path, mode string) childCommand {
	return childCommand{&exec.Cmd{Path: path, Args: []string{path}, Env: []string{childModeVariable + "=" + mode, childRaceExit}, Dir: childDirectory}}
}

func startTestChild(t *testing.T, command childCommand) *child {
	t.Helper()
	c, err := startChild(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.process.Kill()
		<-c.done
	})
	return c
}

func waitExited(t *testing.T, c *child) {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(testWaitLimit):
		t.Fatal("child did not exit")
	}
}

func waitIgnoringTerm(t *testing.T, c *child) {
	t.Helper()
	deadline := time.Now().Add(testWaitLimit)
	for time.Now().Before(deadline) {
		status, err := os.ReadFile("/proc/" + strconv.Itoa(c.process.Pid) + "/status")
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(status), "\n") {
			if value, found := strings.CutPrefix(line, ignoredSignalsKey); found {
				mask, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
				if err == nil && mask&(1<<(uint(syscall.SIGTERM)-1)) != 0 {
					return
				}
			}
		}
		time.Sleep(testPollInterval)
	}
	t.Fatal("child never ignored SIGTERM")
}

func testRecord(t *testing.T, c *child) ProcessRecord {
	t.Helper()
	info, err := os.Stat(selfExecutable(t))
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	return ProcessRecord{Owner: testOwner(), Process: c.identity, Executable: FileIdentity{Device: uint64(stat.Dev), Inode: stat.Ino}}
}

func TestCommandContextSetsCancel(t *testing.T) {
	if exec.CommandContext(context.Background(), childSecretPath).Cancel == nil {
		t.Fatal("CommandContext no longer sets Cancel; startChild cannot tell a request-bound command")
	}
	if exec.Command(childSecretPath).Cancel != nil {
		t.Fatal("Command sets Cancel")
	}
}

func TestStartChildRefusesUnsafeCommands(t *testing.T) {
	self := selfExecutable(t)
	started := testChildCommand(self, childModeExit).cmd
	if err := started.Run(); err != nil {
		t.Fatal(err)
	}
	pipeReader, pipeWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pipeReader.Close()
	defer pipeWriter.Close()

	for name, cmd := range map[string]*exec.Cmd{
		"nil":           nil,
		"relative path": testChildCommand("transport.test", childModeExit).cmd,
		"inherited env": {Path: self, Args: []string{self}},
		"already run":   started,
		"request bound": func() *exec.Cmd { c := exec.CommandContext(context.Background(), self); c.Env = []string{}; return c }(),
		"stdin": func() *exec.Cmd {
			c := testChildCommand(self, childModeExit).cmd
			c.Stdin = strings.NewReader("")
			return c
		}(),
		"stdout": func() *exec.Cmd { c := testChildCommand(self, childModeExit).cmd; c.Stdout = pipeWriter; return c }(),
		"stderr": func() *exec.Cmd { c := testChildCommand(self, childModeExit).cmd; c.Stderr = pipeWriter; return c }(),
		"extra files": func() *exec.Cmd {
			c := testChildCommand(self, childModeExit).cmd
			c.ExtraFiles = []*os.File{pipeReader}
			return c
		}(),
		"missing binary": testChildCommand(childSecretPath, childModeExit).cmd,
	} {
		c, err := startChild(context.Background(), childCommand{cmd})
		if !errors.Is(err, ErrChildStart) || c != nil {
			t.Errorf("%s: accepted (%v)", name, err)
			continue
		}
		if strings.Contains(err.Error(), childSecretPath) {
			t.Errorf("%s: cause reflected: %v", name, err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c, err := startChild(ctx, testChildCommand(self, childModeWait)); !errors.Is(err, context.Canceled) || c != nil {
		t.Fatalf("canceled context started a child: %v", err)
	}
}

func TestChildCapturesIdentity(t *testing.T) {
	c := startTestChild(t, testChildCommand(selfExecutable(t), childModeWait))

	again, err := captureProcess(c.process.Pid)
	if err != nil || again != c.identity || c.identity.PID != c.process.Pid {
		t.Fatalf("identity %+v, again %+v (%v)", c.identity, again, err)
	}
	boot, err := readBootID()
	if err != nil || boot != c.identity.BootID {
		t.Fatalf("boot ID %q (%v)", boot, err)
	}

	record := testRecord(t, c)
	view, err := inspectProcess(record.Process)
	if err != nil || view.executable != record.Executable || !strings.Contains(view.status, "Uid:") {
		t.Fatalf("view %+v (%v)", view, err)
	}
	if observation := inspectProcessRecord(record); observation.State != ResourcesPresent || observation.Owner != record.Owner {
		t.Fatalf("live child observed as %+v", observation)
	}

	if err := c.stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !c.exited() {
		t.Fatal("stop returned before the child was reaped")
	}
	if state := classifyProcess(record); state != ResourcesAbsent {
		t.Fatalf("stopped child classified %d", state)
	}
}

func TestChildStopEscalatesToKill(t *testing.T) {
	c := startTestChild(t, testChildCommand(selfExecutable(t), childModeIgnoreTerm))
	waitIgnoringTerm(t, c)
	c.grace = testStopGrace

	started := time.Now()
	if err := c.stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed < testStopGrace {
		t.Fatalf("stopped in %v, before the grace period", elapsed)
	}
	if !c.exited() {
		t.Fatal("child not reaped")
	}
}

func TestChildNormalExit(t *testing.T) {
	c := startTestChild(t, testChildCommand(selfExecutable(t), childModeExit))
	waitExited(t, c)

	if err := c.stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state := classifyProcess(testRecord(t, c)); state != ResourcesAbsent {
		t.Fatalf("exited child classified %d", state)
	}
}

func TestChildStopUnconfirmedAtDeadline(t *testing.T) {
	c := startTestChild(t, testChildCommand(selfExecutable(t), childModeIgnoreTerm))
	waitIgnoringTerm(t, c)
	c.grace = childLifetime

	ctx, cancel := context.WithTimeout(context.Background(), testStopGrace)
	defer cancel()
	if err := c.stop(ctx); !errors.Is(err, ErrChildStopUnconfirmed) {
		t.Fatalf("want unconfirmed, got %v", err)
	}
	if c.exited() {
		t.Fatal("child exited despite ignoring SIGTERM")
	}
}

func TestChildStopCanceledContext(t *testing.T) {
	c := startTestChild(t, testChildCommand(selfExecutable(t), childModeWait))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := c.stop(ctx); !errors.Is(err, ErrChildStopUnconfirmed) || !errors.Is(err, context.Canceled) {
		t.Fatalf("want unconfirmed, got %v", err)
	}
	if state := classifyProcess(testRecord(t, c)); state != ResourcesPresent {
		t.Fatalf("child classified %d after a refused stop", state)
	}
	if err := c.stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestProcessRecordRefusesReuse(t *testing.T) {
	c := startTestChild(t, testChildCommand(selfExecutable(t), childModeWait))
	record := testRecord(t, c)
	if state := classifyProcess(record); state != ResourcesPresent {
		t.Fatalf("live child classified %d", state)
	}

	reused := record
	reused.Process.StartTime++
	otherBoot := record
	otherBoot.Process.BootID = testBootID
	corrupt := record
	corrupt.Owner = Owner{}
	unknownPID := record
	unknownPID.Process.PID = 0

	for name, tc := range map[string]struct {
		record ProcessRecord
		want   ResourceState
	}{
		"reused PID":  {reused, ResourcesAbsent},
		"other boot":  {otherBoot, ResourcesAbsent},
		"corrupt":     {corrupt, ResourcesUnknown},
		"invalid PID": {unknownPID, ResourcesUnknown},
	} {
		if state := classifyProcess(tc.record); state != tc.want {
			t.Errorf("%s: classified %d, want %d", name, state, tc.want)
		}
		if _, err := verifyProcess(tc.record, 1, 1); !errors.Is(err, ErrChildIdentity) {
			t.Errorf("%s: verified (%v)", name, err)
		}
	}
}

func TestAwaitProcessRefusesUndroppedChild(t *testing.T) {
	c := startTestChild(t, testChildCommand(selfExecutable(t), childModeWait))
	record := testRecord(t, c)

	ctx, cancel := context.WithTimeout(context.Background(), testWaitLimit)
	defer cancel()
	if err := awaitProcess(ctx, record, uint32(os.Getuid()), uint32(os.Getgid())); !errors.Is(err, ErrChildIdentity) {
		t.Fatalf("undropped child accepted: %v", err)
	}
}

func TestAwaitProcessBoundedBeforeExec(t *testing.T) {
	c := startTestChild(t, testChildCommand(selfExecutable(t), childModeWait))
	record := testRecord(t, c)
	record.Executable.Inode++

	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), testStopGrace)
	defer cancel()
	if err := awaitProcess(ctx, record, uint32(os.Getuid()), uint32(os.Getgid())); !errors.Is(err, ErrChildIdentity) {
		t.Fatalf("other executable accepted: %v", err)
	}
	if elapsed := time.Since(started); elapsed < testStopGrace || elapsed > execVerifyTimeout {
		t.Fatalf("waited %v: the identity was read before the recorded executable ran, or the wait was unbounded", elapsed)
	}
}
