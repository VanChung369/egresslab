package agent

import (
	"bytes"
	"context"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// A command killed at its deadline returns even while a process it left in its own group holds its
// output open.
func TestIsolatedCommandWaitIsBounded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	var output bytes.Buffer

	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "sleep 30 & wait")
	cmd.Stdout = &output
	isolateFromTerminalSignals(cmd)

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	group := cmd.Process.Pid
	done := make(chan struct{})

	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("Wait still held by the command's leftover process")
	}

	_ = syscall.Kill(-group, syscall.SIGKILL)
	<-done
}
