//go:build linux

package transport

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// The kernel facts recovery rests on: an unreaped zombie is Present, and a /proc descriptor held across
// the reap fails with proof that the process is gone.
func TestProcessDescriptorAcrossReap(t *testing.T) {
	cmd := exec.Command(selfExecutable(t))
	cmd.Env = []string{childModeVariable + "=" + childModeExit, childRaceExit}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := false
	defer func() {
		if !reaped {
			_ = cmd.Wait()
		}
	}()
	identity, err := captureProcess(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	record := ProcessRecord{Owner: testOwner(), Process: identity, Executable: testStoreExecutable}
	dir, err := awaitZombie(t, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(dir)
	if state := classifyProcess(record); state != ResourcesPresent {
		t.Fatalf("zombie classified %d", state)
	}
	reaped = true
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := confirmProcess(dir, identity.StartTime); !errors.Is(err, errProcessGone) {
		t.Fatalf("held descriptor after reap: %v", err)
	}
	if state := classifyProcess(record); state != ResourcesAbsent {
		t.Fatalf("reaped classified %d", state)
	}
}

func awaitZombie(t *testing.T, identity ProcessIdentity) (int, error) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		dir, state, err := locateProcess(identity)
		if err != nil {
			return -1, err
		}
		if state == zombieState {
			return dir, nil
		}
		syscall.Close(dir)
	}
	return -1, os.ErrDeadlineExceeded
}
