//go:build unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const desktopInputChildEnv = "EGRESSLAB_TEST_DESKTOP_INPUT_CHILD"

// The child reads its inherited stdin pipe, which the parent keeps open, and stops the read by deadline.
func TestDesktopInputChild(t *testing.T) {
	if os.Getenv(desktopInputChildEnv) == "" {
		t.Skip("child process only")
	}

	input := desktopInput()
	if input == os.Stdin {
		fmt.Println("stdin was not made pollable")
		os.Exit(1)
	}

	done := make(chan error, 1)
	go func() {
		_, err := input.Read(make([]byte, 1))
		done <- err
	}()

	time.Sleep(100 * time.Millisecond)

	if err := input.SetReadDeadline(time.Now()); err != nil {
		fmt.Println("no read deadline:", err)
		os.Exit(1)
	}

	select {
	case err := <-done:
		fmt.Println("stopped:", err != nil)
	case <-time.After(2 * time.Second):
		fmt.Println("the read was not stopped")
		os.Exit(1)
	}

	os.Exit(0)
}

func TestDesktopInputStopsAnInheritedPipe(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(executable, "-test.run=^TestDesktopInputChild$")
	cmd.Env = append(os.Environ(), desktopInputChildEnv+"=1")

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()

	var output strings.Builder
	cmd.Stdout = &output

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	select {
	case err := <-exited:
		if err != nil || !strings.Contains(output.String(), "stopped: true") {
			t.Fatalf("child: %v %q", err, output.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the child's read of its open stdin pipe was never stopped")
	}
}
