//go:build windows || linux || darwin

package control

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	endpointChildModeEnv     = "EGRESSLAB_TEST_ENDPOINT_CHILD"
	endpointChildDirEnv      = "EGRESSLAB_TEST_ENDPOINT_DIR"
	endpointChildEndpointEnv = "EGRESSLAB_TEST_ENDPOINT_ID"
	endpointChildPortEnv     = "EGRESSLAB_TEST_ENDPOINT_PORT"

	endpointRaceRounds   = 6
	endpointChildTimeout = 30 * time.Second
	unrelatedEndpointMax = 3 * time.Second
	endpointPortBase     = 20000
)

// TestEndpointSubprocess is the child of the cross-process endpoint tests: the test binary run again
// as a second OS process, as a lab CLI next to the desktop. Without the environment it does nothing.
func TestEndpointSubprocess(t *testing.T) {
	mode := os.Getenv(endpointChildModeEnv)
	if mode == "" {
		return
	}

	dir := os.Getenv(endpointChildDirEnv)
	id := os.Getenv(endpointChildEndpointEnv)

	// Every mode acts on the parent's line, so both sides start together; EOF also starts it.
	fmt.Println("child-ready")
	stdin := bufio.NewReader(os.Stdin)
	_, _ = stdin.ReadString('\n')

	switch mode {
	case "serve":
		credentials, serving, err := ServedEndpointCredentials(dir, newSeedSigner(), id)
		if err != nil {
			fmt.Println("result=" + endpointOutcome(err))
			return
		}
		defer serving.Close()

		fmt.Println("result=served " + passwordDigest(credentials))

		// Serve until the parent closes stdin or kills this process.
		_, _ = io.Copy(io.Discard, stdin)

	case "load":
		credentials, err := LoadEndpointCredentials(dir, newSeedSigner(), id)
		if err != nil {
			fmt.Println("result=" + endpointOutcome(err))
			return
		}

		fmt.Println("result=loaded " + passwordDigest(credentials))

	case "rotate":
		credentials, err := RotateEndpointCredentials(dir, newSeedSigner(), id)
		if err != nil {
			fmt.Println("result=" + endpointOutcome(err))
			return
		}

		fmt.Println("result=rotated " + passwordDigest(credentials))

	case "update-port":
		port, err := strconv.Atoi(os.Getenv(endpointChildPortEnv))
		if err != nil {
			t.Fatal(err)
		}

		store, err := NewStore(filepath.Join(dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}

		if _, err := store.UpdateEndpointPort(id, port); err != nil {
			fmt.Println("result=" + endpointOutcome(err))
			return
		}

		fmt.Println("result=updated")

	default:
		t.Fatal("unknown endpoint child mode")
	}
}

func endpointOutcome(err error) string {
	switch {
	case errors.Is(err, ErrNotFound):
		return "not-found"
	case errors.Is(err, ErrEndpointServed):
		return lostLock
	case errors.Is(err, ErrEndpointCredentialsBusy):
		return "credentials-busy"
	}

	return "error " + err.Error()
}

func passwordDigest(credentials EndpointCredentials) string {
	sum := sha256.Sum256([]byte(credentials.Username + ":" + credentials.Password))
	return hex.EncodeToString(sum[:8])
}

type endpointChild struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan string
	exited bool
}

// startEndpointChild starts a child in mode and waits until it is ready to act.
func startEndpointChild(t *testing.T, mode, dir, endpointID string, port int) *endpointChild {
	t.Helper()

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), endpointChildTimeout)
	t.Cleanup(cancel)

	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestEndpointSubprocess$")
	cmd.Env = append(os.Environ(), endpointChildModeEnv+"="+mode, endpointChildDirEnv+"="+dir,
		endpointChildEndpointEnv+"="+endpointID, endpointChildPortEnv+"="+strconv.Itoa(port))
	cmd.Stderr = os.Stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	child := &endpointChild{cmd: cmd, stdin: stdin, lines: make(chan string, 8)}
	t.Cleanup(child.stop)

	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			child.lines <- scanner.Text()
		}
		close(child.lines)
	}()

	if line := child.next(t, "child-ready"); line == "" {
		t.Fatal("the child did not start")
	}

	return child
}

// next waits for the first line with prefix and returns it.
func (c *endpointChild) next(t *testing.T, prefix string) string {
	t.Helper()

	timeout := time.After(endpointChildTimeout)

	for {
		select {
		case line, open := <-c.lines:
			if !open {
				t.Fatalf("the child exited before %q", prefix)
			}
			if strings.HasPrefix(line, prefix) {
				return line
			}
		case <-timeout:
			t.Fatalf("no %q from the child", prefix)
		}
	}
}

func (c *endpointChild) start(t *testing.T) {
	t.Helper()

	if _, err := io.WriteString(c.stdin, "go\n"); err != nil {
		t.Fatal(err)
	}
}

func (c *endpointChild) result(t *testing.T) string {
	t.Helper()
	return strings.TrimPrefix(c.next(t, "result="), "result=")
}

// stop ends a serving child cleanly: closing stdin releases its serving lock as a stop does.
func (c *endpointChild) stop() {
	if c.exited {
		return
	}
	c.exited = true
	_ = c.stdin.Close()
	_ = c.cmd.Wait()
}

func (c *endpointChild) kill() {
	if c.exited {
		return
	}
	c.exited = true
	_ = c.cmd.Process.Kill()
	_ = c.cmd.Wait()
}

func raceEndpoint(t *testing.T, store *Store, profileID string, round int) ProxyEndpoint {
	t.Helper()

	endpoint, err := store.CreateEndpoint(fmt.Sprintf("Race %d", round), ProxyProtocolSOCKS5, profileID, endpointPortBase+round)
	if err != nil {
		t.Fatal(err)
	}

	return endpoint
}

func raceStore(t *testing.T) (string, *Store, string) {
	t.Helper()

	dir := t.TempDir()
	store, err := NewStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	profile, err := store.CreateProfile("Race")
	if err != nil {
		t.Fatal(err)
	}

	return dir, store, profile.ID
}

func credentialRecordExists(t *testing.T, dir, endpointID string) bool {
	t.Helper()

	_, err := os.Stat(filepath.Join(dir, endpointCredentialDir, endpointID))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	return err == nil
}

// lostLock: what a side that waited past the serving lock's wait for the other side answers.
const lostLock = "served-elsewhere"

// A start in another process and a delete here: exactly one wins.
func TestEndpointStartAndDeleteAcrossProcesses(t *testing.T) {
	dir, store, profileID := raceStore(t)

	for round := range endpointRaceRounds {
		endpoint := raceEndpoint(t, store, profileID, round)
		child := startEndpointChild(t, "serve", dir, endpoint.ID, 0)

		child.start(t)
		deleted := store.DeleteEndpoint(endpoint.ID)
		served := child.result(t)

		switch {
		case deleted == nil && (served == "not-found" || served == lostLock):
			if requireStoredEndpoint(dir, endpoint.ID) == nil || credentialRecordExists(t, dir, endpoint.ID) {
				t.Fatalf("round %d: the deleted endpoint or its record is still there", round)
			}
		case errors.Is(deleted, ErrEndpointServed) && strings.HasPrefix(served, "served "):
			if err := requireStoredEndpoint(dir, endpoint.ID); err != nil {
				t.Fatalf("round %d: the served endpoint was deleted: %v", round, err)
			}
		default:
			t.Fatalf("round %d: delete %v, start %q", round, deleted, served)
		}

		child.stop()
	}
}

// A rotation in another process and a start here: the listener always holds the credentials in force.
func TestEndpointStartAndRotateAcrossProcesses(t *testing.T) {
	dir, store, profileID := raceStore(t)
	signer := newSeedSigner()

	for round := range endpointRaceRounds {
		endpoint := raceEndpoint(t, store, profileID, round)
		if _, err := LoadEndpointCredentials(dir, signer, endpoint.ID); err != nil {
			t.Fatal(err)
		}

		child := startEndpointChild(t, "rotate", dir, endpoint.ID, 0)

		child.start(t)
		served, serving, err := ServedEndpointCredentials(dir, signer, endpoint.ID)
		if errors.Is(err, ErrEndpointServed) {
			if rotated := child.result(t); !strings.HasPrefix(rotated, "rotated ") {
				t.Fatalf("round %d: start refused, rotation %q", round, rotated)
			}
			continue
		}
		if err != nil {
			t.Fatalf("round %d: start: %v", round, err)
		}
		rotated := child.result(t)

		current, err := LoadEndpointCredentials(dir, signer, endpoint.ID)
		if err != nil || current != served {
			t.Fatalf("round %d: the listener serves credentials that are not in force: %v", round, err)
		}

		if rotated != lostLock && rotated != "rotated "+passwordDigest(served) {
			t.Fatalf("round %d: rotation %q", round, rotated)
		}

		if err := serving.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// A rotation in another process and a delete here never leave a record for a deleted endpoint.
func TestEndpointDeleteAndRotateAcrossProcesses(t *testing.T) {
	dir, store, profileID := raceStore(t)
	signer := newSeedSigner()

	for round := range endpointRaceRounds {
		endpoint := raceEndpoint(t, store, profileID, round)
		if _, err := LoadEndpointCredentials(dir, signer, endpoint.ID); err != nil {
			t.Fatal(err)
		}

		child := startEndpointChild(t, "rotate", dir, endpoint.ID, 0)

		child.start(t)
		deleted := store.DeleteEndpoint(endpoint.ID)
		rotated := child.result(t)

		stored := requireStoredEndpoint(dir, endpoint.ID) == nil
		switch {
		case deleted == nil && !stored:
			if credentialRecordExists(t, dir, endpoint.ID) {
				t.Fatalf("round %d: rotation %q left a record for the deleted endpoint", round, rotated)
			}
			if _, err := RotateEndpointCredentials(dir, signer, endpoint.ID); !errors.Is(err, ErrNotFound) ||
				credentialRecordExists(t, dir, endpoint.ID) {
				t.Fatalf("round %d: a later rotation recreated the record: %v", round, err)
			}
		case errors.Is(deleted, ErrEndpointServed) && stored && strings.HasPrefix(rotated, "rotated "):
		default:
			t.Fatalf("round %d: delete %v, stored %v, rotation %q", round, deleted, stored, rotated)
		}
	}
}

// A port update in another process never brings back an endpoint deleted here.
func TestEndpointDeleteAndPortUpdateAcrossProcesses(t *testing.T) {
	dir, store, profileID := raceStore(t)

	for round := range endpointRaceRounds {
		endpoint := raceEndpoint(t, store, profileID, round)
		moved := endpoint.Port + endpointRaceRounds

		child := startEndpointChild(t, "update-port", dir, endpoint.ID, moved)

		child.start(t)
		deleted := store.DeleteEndpoint(endpoint.ID)
		updated := child.result(t)

		reloaded, err := NewStore(filepath.Join(dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}

		var found *ProxyEndpoint
		for _, item := range reloaded.Endpoints() {
			if item.ID == endpoint.ID {
				found = &item
			}
		}

		switch {
		case deleted == nil:
			if found != nil || (updated != "not-found" && updated != "updated" && updated != lostLock) {
				t.Fatalf("round %d: update %q after the delete: %+v", round, updated, found)
			}
		case errors.Is(deleted, ErrEndpointServed):
			if found == nil || found.Port != moved || updated != "updated" {
				t.Fatalf("round %d: refused delete, update %q, endpoint %+v", round, updated, found)
			}
		default:
			t.Fatalf("round %d: delete %v, update %q", round, deleted, updated)
		}
	}
}

// A listener in another process whose stop has not finished keeps its serving lock: nothing deletes,
// rotates or moves the endpoint until it lets go.
func TestEndpointServedByAnotherProcessIsKept(t *testing.T) {
	dir, store, a, _ := credentialFixture(t)
	signer := newSeedSigner()

	before, err := LoadEndpointCredentials(dir, signer, a)
	if err != nil {
		t.Fatal(err)
	}

	child := startEndpointChild(t, "serve", dir, a, 0)
	child.start(t)
	if served := child.result(t); served != "served "+passwordDigest(before) {
		t.Fatalf("child start: %q", served)
	}

	if err := store.DeleteEndpoint(a); !errors.Is(err, ErrEndpointServed) {
		t.Fatalf("delete while served elsewhere: %v", err)
	}
	if _, err := RotateEndpointCredentials(dir, signer, a); !errors.Is(err, ErrEndpointServed) {
		t.Fatalf("rotation while served elsewhere: %v", err)
	}
	if _, err := store.UpdateEndpointPort(a, endpointPortBase); !errors.Is(err, ErrEndpointServed) {
		t.Fatalf("port change while served elsewhere: %v", err)
	}
	if after, err := LoadEndpointCredentials(dir, signer, a); err != nil || after != before ||
		requireStoredEndpoint(dir, a) != nil {
		t.Fatalf("the served endpoint changed: %v", err)
	}

	child.stop()

	if err := store.DeleteEndpoint(a); err != nil {
		t.Fatalf("delete once the listener stopped: %v", err)
	}
}

// A listener process that crashed releases its serving lock with its life, and only then can the
// endpoint go.
func TestEndpointDeletedOnceAKilledListenerIsGone(t *testing.T) {
	dir, store, a, _ := credentialFixture(t)

	child := startEndpointChild(t, "serve", dir, a, 0)
	child.start(t)
	if served := child.result(t); !strings.HasPrefix(served, "served ") {
		t.Fatalf("child start: %q", served)
	}

	if err := store.DeleteEndpoint(a); !errors.Is(err, ErrEndpointServed) {
		t.Fatalf("delete while the listener lives: %v", err)
	}

	child.kill()

	// Bounded polling, tests only: some platforms release the lock shortly after exit.
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := store.DeleteEndpoint(a)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrEndpointServed) || time.Now().After(deadline) {
			t.Fatalf("delete after the crash: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}

	if credentialRecordExists(t, dir, a) {
		t.Fatal("the crashed listener's endpoint kept its record")
	}
}

// One endpoint served in another process does not hold back changes to another.
func TestAServedEndpointDoesNotDelayAnother(t *testing.T) {
	dir, store, a, b := credentialFixture(t)
	signer := newSeedSigner()

	if _, err := LoadEndpointCredentials(dir, signer, b); err != nil {
		t.Fatal(err)
	}

	child := startEndpointChild(t, "serve", dir, a, 0)
	child.start(t)
	if served := child.result(t); !strings.HasPrefix(served, "served ") {
		t.Fatalf("child start: %q", served)
	}

	began := time.Now()
	if _, err := RotateEndpointCredentials(dir, signer, b); err != nil {
		t.Fatalf("rotate the other endpoint: %v", err)
	}
	if err := store.DeleteEndpoint(b); err != nil {
		t.Fatalf("delete the other endpoint: %v", err)
	}
	if elapsed := time.Since(began); elapsed > unrelatedEndpointMax {
		t.Fatalf("the other endpoint waited %v", elapsed)
	}

	if err := requireStoredEndpoint(dir, a); err != nil {
		t.Fatalf("the served endpoint: %v", err)
	}
}

// A rotation, of generated or custom credentials, is what a new process reads.
func TestRotatedCredentialsSurviveARestart(t *testing.T) {
	signer := newSeedSigner()

	for _, custom := range []bool{false, true} {
		dir, _, a, _ := credentialFixture(t)
		if custom {
			writeCustomCredentials(t, dir, signer, a)
		}

		before, err := LoadEndpointCredentials(dir, signer, a)
		if err != nil {
			t.Fatal(err)
		}

		rotated, err := RotateEndpointCredentials(dir, signer, a)
		if err != nil || rotated == before {
			t.Fatalf("rotation: %v", err)
		}

		child := startEndpointChild(t, "load", dir, a, 0)
		child.start(t)
		if loaded := child.result(t); loaded != "loaded "+passwordDigest(rotated) {
			t.Fatalf("custom %v: a new process read %q", custom, loaded)
		}
		child.stop()
	}
}
