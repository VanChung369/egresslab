//go:build windows || linux || darwin

package control

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

const ownershipOwners = 4

var ownershipNow = reservationTestBase.Add(3 * time.Minute)

func ownershipAdmission(t testing.TB, number int) candidateAdmission {
	t.Helper()

	return testReservationAdmission(t, number, number, number, fmt.Sprintf("9.9.9.%d", 10+number),
		ownershipNow.Add(-11*time.Second))
}

func ownershipStateDir(root string) string { return filepath.Join(root, "controller-data") }

func runOwnershipChild(t *testing.T, mode, dir string) {
	t.Helper()

	number, err := strconv.Atoi(os.Getenv(reservationChildNumberEnv))
	if err != nil || number <= 0 {
		t.Fatal("invalid child number")
	}

	authority, err := OpenReservationAuthority(dir, newSeedSigner())
	if err != nil {
		t.Fatal(err)
	}
	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}
	admission := ownershipAdmission(t, number)
	stateDir := ownershipStateDir(dir)

	fmt.Println("ownership-ready")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')

	for attempt := 0; attempt < 1000; attempt++ {
		if mode == "ownership-reserve" {
			_, err = reserveDurableEgressJournalForRuntime(context.Background(), journal, admission, stateDir,
				func() time.Time { return ownershipNow })
		} else {
			err = authority.WithRuntimeMaintenance(admission.runtime.ID, func() error {
				_, err := UpdateRuntimeState(stateDir, func(s *RuntimeState) error { return s.Untrust(admission.runtime.ID) })
				return err
			})
		}
		if !errors.Is(err, ErrReservationBusy) {
			break
		}
		time.Sleep(time.Duration(1+attempt%5) * time.Millisecond)
	}

	switch {
	case err == nil:
		fmt.Println("ownership-result=done")
	case errors.Is(err, ErrReservationRuntimeChanged), errors.Is(err, ErrReservationBindingChanged):
		fmt.Println("ownership-result=runtime-changed")
	case errors.Is(err, ErrRuntimeReservationsHeld):
		fmt.Println("ownership-result=held")
	default:
		t.Fatal(err)
	}
}

func TestReservationOwnershipAcrossProcesses(t *testing.T) {
	dir, authority, _ := newTestAuthority(t)
	stateDir := ownershipStateDir(dir)

	for number := 1; number <= ownershipOwners; number++ {
		a := ownershipAdmission(t, number)
		changeRuntimeState(t, stateDir, func(s *RuntimeState) error {
			if err := s.Trust(a.runtime); err != nil {
				return err
			}
			return s.SetBinding(a.binding)
		})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	type child struct {
		mode   string
		number int
		stdin  interface{ Close() error }
		write  func(string) error
		lines  *bufio.Scanner
		wait   func() error
	}

	var children []child
	for number := 1; number <= ownershipOwners; number++ {
		for _, mode := range []string{"ownership-reserve", "ownership-untrust"} {
			cmd := reservationChildCommand(t, ctx, mode, dir, number)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			})
			lines := bufio.NewScanner(stdout)
			if !lines.Scan() || lines.Text() != "ownership-ready" {
				t.Fatalf("%s %d never became ready", mode, number)
			}
			children = append(children, child{mode: mode, number: number, stdin: stdin, lines: lines, wait: cmd.Wait,
				write: func(s string) error { _, err := stdin.Write([]byte(s)); return err }})
		}
	}

	for _, c := range children {
		if err := c.write("go\n"); err != nil {
			t.Fatal(err)
		}
		_ = c.stdin.Close()
	}

	outcome := map[string]string{}
	for _, c := range children {
		result := ""
		for c.lines.Scan() {
			if text := c.lines.Text(); len(text) > len("ownership-result=") && text[:len("ownership-result=")] == "ownership-result=" {
				result = text[len("ownership-result="):]
			}
		}
		if err := c.wait(); err != nil || result == "" {
			t.Fatalf("%s %d: %v, result %q", c.mode, c.number, err, result)
		}
		outcome[fmt.Sprintf("%s-%d", c.mode, c.number)] = result
	}

	holds, err := authority.List()
	if err != nil {
		t.Fatal(err)
	}
	state, err := LoadRuntimeState(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	held := map[string]bool{}
	for _, hold := range holds {
		held[hold.Owner.RuntimeID] = true
	}

	for number := 1; number <= ownershipOwners; number++ {
		a := ownershipAdmission(t, number)
		_, trusted := state.RuntimeFor(a.runtime.Provider, a.runtime.Target)
		reserved := outcome[fmt.Sprintf("ownership-reserve-%d", number)] == "done"
		untrusted := outcome[fmt.Sprintf("ownership-untrust-%d", number)] == "done"

		if reserved == !held[a.runtime.ID] || untrusted == trusted || reserved == untrusted {
			t.Fatalf("runtime %d: outcomes %v, held %v, trusted %v", number, outcome, held[a.runtime.ID], trusted)
		}
	}
	t.Logf("outcomes: %v", outcome)
}
