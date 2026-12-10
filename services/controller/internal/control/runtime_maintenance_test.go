//go:build darwin || linux || windows

package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func untrustUnheld(authority *ReservationAuthority, stateDir, runtimeID string) error {
	return authority.WithRuntimeHolds(runtimeID, func(held []EgressReservation) error {
		if len(held) > 0 {
			return ErrRuntimeReservationsHeld
		}
		_, err := UpdateRuntimeState(stateDir, func(s *RuntimeState) error { return s.Untrust(runtimeID) })
		return err
	})
}

func testRuntimeID(number int) string { return fmt.Sprintf("runtime_%032x", number) }

func reserveTestHold(t *testing.T, journal reservationJournalSpec, number int) EgressReservation {
	t.Helper()
	base := reservationTestBase
	hold, err := reserveDurableEgressJournal(t.Context(), journal,
		testReservationAdmission(t, number, number, number, fmt.Sprintf("8.8.%d.4", number), base),
		func() time.Time { return base.Add(11 * time.Second) })
	if err != nil {
		t.Fatal(err)
	}
	return hold
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func fencePath(journal reservationJournalSpec) string {
	return filepath.Join(journal.directory, maintenanceFenceFile)
}

func sealed(ticket MaintenanceTicket) MaintenanceReceipt {
	return MaintenanceReceipt{MaintenanceTicket: ticket, State: MaintenanceSealed}
}

func TestRuntimeHoldsLetReadersInAndKeepWritersOut(t *testing.T) {
	_, authority, _ := newTestAuthority(t)
	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}
	hold := reserveTestHold(t, journal, 1)
	commandErr := errors.New("command failed")
	if err := authority.WithRuntimeHolds(testRuntimeID(2), func(held []EgressReservation) error {
		if len(held) != 0 {
			t.Fatal("another runtime's hold was reported")
		}
		if items, err := authority.List(); err != nil || len(items) != 1 || items[0].ID != hold.ID {
			t.Fatalf("reader blocked or hold changed: %v", err)
		}
		if writer, err := journal.open(); !errors.Is(err, ErrReservationBusy) {
			if err == nil {
				_ = writer.Close()
			}
			t.Fatalf("writer was not held off: %v", err)
		}
		return commandErr
	}); !errors.Is(err, commandErr) {
		t.Fatalf("lost the callback error: %v", err)
	}
	writer, err := journal.open()
	if err != nil {
		t.Fatalf("the journal lock leaked: %v", err)
	}
	_ = writer.Close()
}

func TestMaintenanceIsRefusedWhileTheRuntimeHoldsAnAddress(t *testing.T) {
	_, authority, _ := newTestAuthority(t)
	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}
	hold := reserveTestHold(t, journal, 1)
	before := journalFileBytes(t, journal)

	if _, err := authority.BeginRuntimeMaintenance(hold.Owner.RuntimeID); !errors.Is(err, ErrRuntimeReservationsHeld) {
		t.Fatalf("maintenance began under a hold: %v", err)
	}
	if _, err := os.Lstat(fencePath(journal)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused begin left a fence: %v", err)
	}
	if _, err := authority.BeginRuntimeMaintenance(testRuntimeID(2)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(journalFileBytes(t, journal), before) {
		t.Fatal("maintenance changed the journal")
	}
}

func TestMaintenanceFenceOutlivesItsAuthorityHandle(t *testing.T) {
	dir, authority, signer := newTestAuthority(t)
	ticket, err := authority.BeginRuntimeMaintenance(testRuntimeID(1))
	if err != nil {
		t.Fatal(err)
	}
	info := authority.Info()
	if ticket.Version != maintenanceVersion || !maintenanceIDPattern.MatchString(ticket.ID) ||
		ticket.RuntimeID != testRuntimeID(1) || ticket.AuthorityID != info.ID || ticket.PublicKeySHA256 != info.PublicKeySHA256 {
		t.Fatalf("ticket: %+v", ticket)
	}

	reopened, err := OpenReservationAuthority(dir, signer)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := reopened.RuntimeMaintenance()
	if err != nil || pending == nil || *pending != ticket {
		t.Fatalf("pending after reopening: %+v, %v", pending, err)
	}
	if _, err := reopened.BeginRuntimeMaintenance(testRuntimeID(2)); !errors.Is(err, ErrRuntimeMaintenancePending) ||
		!strings.Contains(err.Error(), ticket.ID) {
		t.Fatalf("a second maintenance began: %v", err)
	}
	resumed, err := reopened.PendingRuntimeMaintenance(testRuntimeID(1))
	if err != nil || resumed != ticket {
		t.Fatalf("resume ticket: %+v, %v", resumed, err)
	}
	if _, err := reopened.PendingRuntimeMaintenance(testRuntimeID(2)); !errors.Is(err, ErrMaintenanceNotPending) {
		t.Fatalf("resume of another runtime: %v", err)
	}
}

func TestConcurrentMaintenanceBeginsHaveOneWinner(t *testing.T) {
	_, authority, _ := newTestAuthority(t)
	const contenders = 8

	var wg sync.WaitGroup
	tickets := make(chan MaintenanceTicket, contenders)
	errs := make(chan error, contenders)
	start := make(chan struct{})
	for number := 1; number <= contenders; number++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for attempt := 0; ; attempt++ {
				ticket, err := authority.BeginRuntimeMaintenance(testRuntimeID(number))
				if errors.Is(err, ErrReservationBusy) && attempt < 1000 {
					time.Sleep(time.Millisecond)
					continue
				}
				if err != nil {
					errs <- err
					return
				}
				tickets <- ticket
				return
			}
		}()
	}
	close(start)
	wg.Wait()
	close(tickets)
	close(errs)

	var won []MaintenanceTicket
	for ticket := range tickets {
		won = append(won, ticket)
	}
	for err := range errs {
		if !errors.Is(err, ErrRuntimeMaintenancePending) {
			t.Fatalf("loser: %v", err)
		}
	}
	pending, err := authority.RuntimeMaintenance()
	if len(won) != 1 || err != nil || pending == nil || *pending != won[0] {
		t.Fatalf("winners %+v, fence %+v, %v", won, pending, err)
	}
}

func TestCorruptMaintenanceFenceFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, path string, ticket MaintenanceTicket)
	}{
		{"empty", func(t *testing.T, path string, _ MaintenanceTicket) { writeTestFile(t, path, nil) }},
		{"not json", func(t *testing.T, path string, _ MaintenanceTicket) { writeTestFile(t, path, []byte("{")) }},
		{"not canonical", func(t *testing.T, path string, ticket MaintenanceTicket) {
			writeTestFile(t, path, append(mustJSON(t, ticket), '\n'))
		}},
		{"unknown field", func(t *testing.T, path string, ticket MaintenanceTicket) {
			writeTestFile(t, path, mustJSON(t, sealed(ticket)))
		}},
		{"two values", func(t *testing.T, path string, ticket MaintenanceTicket) {
			writeTestFile(t, path, append(mustJSON(t, ticket), mustJSON(t, ticket)...))
		}},
		{"too large", func(t *testing.T, path string, _ MaintenanceTicket) {
			writeTestFile(t, path, bytes.Repeat([]byte(" "), maintenanceFenceLimit+1))
		}},
		{"other authority", func(t *testing.T, path string, ticket MaintenanceTicket) {
			ticket.AuthorityID = "authority_" + strings.Repeat("e", 32)
			writeTestFile(t, path, mustJSON(t, ticket))
		}},
		{"other key", func(t *testing.T, path string, ticket MaintenanceTicket) {
			ticket.PublicKeySHA256 = strings.Repeat("ab", 32)
			writeTestFile(t, path, mustJSON(t, ticket))
		}},
		{"bad id", func(t *testing.T, path string, ticket MaintenanceTicket) {
			ticket.ID = "maintenance_" + strings.Repeat("G", 32)
			writeTestFile(t, path, mustJSON(t, ticket))
		}},
		{"bad runtime", func(t *testing.T, path string, ticket MaintenanceTicket) {
			ticket.RuntimeID = "runtime_x"
			writeTestFile(t, path, mustJSON(t, ticket))
		}},
		{"other version", func(t *testing.T, path string, ticket MaintenanceTicket) {
			ticket.Version = maintenanceVersion + 1
			writeTestFile(t, path, mustJSON(t, ticket))
		}},
		{"directory", func(t *testing.T, path string, _ MaintenanceTicket) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink", func(t *testing.T, path string, ticket MaintenanceTicket) {
			target := filepath.Join(t.TempDir(), "fence.json")
			writeTestFile(t, target, mustJSON(t, ticket))
			if err := os.Symlink(target, path); err != nil {
				if runtime.GOOS == "windows" {
					t.Skip(err)
				}
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, authority, _ := newTestAuthority(t)
			journal, err := authority.journal()
			if err != nil {
				t.Fatal(err)
			}
			info := authority.Info()
			ticket := MaintenanceTicket{Version: maintenanceVersion, ID: "maintenance_" + strings.Repeat("1", 32),
				RuntimeID: testRuntimeID(1), AuthorityID: info.ID, PublicKeySHA256: info.PublicKeySHA256}
			tc.write(t, fencePath(journal), ticket)
			before := journalFileBytes(t, journal)

			mismatch := func(what string, err error) {
				t.Helper()
				if !errors.Is(err, ErrMaintenanceIdentityMismatch) {
					t.Fatalf("%s: %v", what, err)
				}
			}
			_, err = authority.BeginRuntimeMaintenance(testRuntimeID(2))
			mismatch("begin", err)
			_, err = authority.RuntimeMaintenance()
			mismatch("status", err)
			_, err = authority.PendingRuntimeMaintenance(testRuntimeID(1))
			mismatch("resume", err)
			mismatch("finish", authority.FinishRuntimeMaintenance(sealed(ticket)))
			mismatch("holds", authority.WithRuntimeHolds(testRuntimeID(2), func([]EgressReservation) error { return nil }))
			_, err = reserveDurableEgressJournal(t.Context(), journal,
				testReservationAdmission(t, 2, 2, 2, "8.8.2.4", reservationTestBase),
				func() time.Time { return reservationTestBase.Add(11 * time.Second) })
			mismatch("reserve", err)

			if !bytes.Equal(journalFileBytes(t, journal), before) {
				t.Fatal("journal changed")
			}
			if _, err := os.Lstat(fencePath(journal)); err != nil {
				t.Fatalf("the damaged fence was removed: %v", err)
			}
		})
	}
}

func TestFencedRuntimeCannotReserveOrBeUntrusted(t *testing.T) {
	_, authority, _ := newTestAuthority(t)
	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	for number := 1; number <= 2; number++ {
		a := testReservationAdmission(t, number, number, number, "8.8.4.4", reservationTestBase)
		changeRuntimeState(t, stateDir, func(s *RuntimeState) error { return s.Trust(a.runtime) })
	}
	ticket, err := authority.BeginRuntimeMaintenance(testRuntimeID(1))
	if err != nil {
		t.Fatal(err)
	}
	before := journalFileBytes(t, journal)

	base := reservationTestBase
	clock := func() time.Time { return base.Add(11 * time.Second) }
	if _, err := reserveDurableEgressJournal(t.Context(), journal,
		testReservationAdmission(t, 1, 1, 1, "8.8.1.4", base), clock); !errors.Is(err, ErrRuntimeMaintenancePending) {
		t.Fatalf("fenced reserve: %v", err)
	}
	if !bytes.Equal(journalFileBytes(t, journal), before) {
		t.Fatal("a fenced reserve changed the journal")
	}
	if err := untrustUnheld(authority, stateDir, testRuntimeID(1)); !errors.Is(err, ErrRuntimeMaintenancePending) {
		t.Fatalf("fenced untrust: %v", err)
	}
	state, err := LoadRuntimeState(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if rt, ok := state.RuntimeFor("wsl", "Ubuntu-1"); !ok || rt.ID != testRuntimeID(1) {
		t.Fatal("the fenced runtime was untrusted")
	}

	other := reserveTestHold(t, journal, 2)
	if err := authority.WithRuntimeHolds(testRuntimeID(2), func(held []EgressReservation) error {
		if len(held) != 1 || held[0].ID != other.ID {
			t.Fatalf("held: %+v", held)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if pending, err := authority.RuntimeMaintenance(); err != nil || pending == nil || *pending != ticket {
		t.Fatalf("the fence changed: %+v, %v", pending, err)
	}
}

func TestEveryAdmissionPathHonorsMaintenance(t *testing.T) {
	everyAdmissionPath(t, ErrRuntimeMaintenancePending, func(t *testing.T, authority *ReservationAuthority, trust ReservationContext) {
		if _, err := authority.BeginRuntimeMaintenance(trust.Runtime.ID); err != nil {
			t.Fatal(err)
		}
	})
}

func TestFinishNeedsTheSealedReceiptOfThePendingFence(t *testing.T) {
	_, authority, _ := newTestAuthority(t)
	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}
	reserveTestHold(t, journal, 2)
	ticket, err := authority.BeginRuntimeMaintenance(testRuntimeID(1))
	if err != nil {
		t.Fatal(err)
	}
	fence, err := os.ReadFile(fencePath(journal))
	if err != nil {
		t.Fatal(err)
	}
	before := journalFileBytes(t, journal)

	for name, change := range map[string]func(*MaintenanceReceipt){
		"not sealed":      func(r *MaintenanceReceipt) { r.State = "open" },
		"other id":        func(r *MaintenanceReceipt) { r.ID = "maintenance_" + strings.Repeat("2", 32) },
		"other runtime":   func(r *MaintenanceReceipt) { r.RuntimeID = testRuntimeID(2) },
		"other authority": func(r *MaintenanceReceipt) { r.AuthorityID = "authority_" + strings.Repeat("e", 32) },
		"other key":       func(r *MaintenanceReceipt) { r.PublicKeySHA256 = strings.Repeat("ab", 32) },
		"other version":   func(r *MaintenanceReceipt) { r.Version = maintenanceVersion + 1 },
	} {
		receipt := sealed(ticket)
		change(&receipt)
		if err := authority.FinishRuntimeMaintenance(receipt); !errors.Is(err, ErrMaintenanceIdentityMismatch) {
			t.Fatalf("%s: %v", name, err)
		}
		if now, err := os.ReadFile(fencePath(journal)); err != nil || !bytes.Equal(now, fence) {
			t.Fatalf("%s changed the fence: %v", name, err)
		}
	}

	if err := authority.FinishRuntimeMaintenance(sealed(ticket)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(fencePath(journal)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fence kept: %v", err)
	}
	if err := authority.FinishRuntimeMaintenance(sealed(ticket)); !errors.Is(err, ErrMaintenanceNotPending) {
		t.Fatalf("second finish: %v", err)
	}
	if !bytes.Equal(journalFileBytes(t, journal), before) {
		t.Fatal("maintenance changed the journal")
	}
	if _, err := reserveDurableEgressJournal(t.Context(), journal,
		testReservationAdmission(t, 1, 1, 1, "8.8.1.4", reservationTestBase),
		func() time.Time { return reservationTestBase.Add(11 * time.Second) }); err != nil {
		t.Fatalf("reserve after the fence: %v", err)
	}
}

func TestMaintenanceFenceSurvivesAKilledController(t *testing.T) {
	dir, _, signer := newTestAuthority(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := reservationChildCommand(t, ctx, "maintenance-begin", dir, 1)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	var id string
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		if value, ok := strings.CutPrefix(lines.Text(), "maintenance="); ok {
			id = value
			break
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	authority, err := OpenReservationAuthority(dir, signer)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := authority.RuntimeMaintenance()
	if err != nil || pending == nil || pending.ID != id || pending.RuntimeID != testRuntimeID(1) {
		t.Fatalf("fence after the kill: %+v, %v", pending, err)
	}
}

func runMaintenanceBeginChild(t *testing.T, dir string) {
	authority, err := OpenReservationAuthority(dir, newSeedSigner())
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := authority.BeginRuntimeMaintenance(testRuntimeID(1))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("maintenance=" + ticket.ID)
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}

func TestReserveAndMaintenanceNeverBothWin(t *testing.T) {
	retry := func(run func() error) error {
		for attempt := 0; ; attempt++ {
			err := run()
			if !errors.Is(err, ErrReservationBusy) || attempt >= 1000 {
				return err
			}
			time.Sleep(time.Millisecond)
		}
	}
	outcomes := map[string]int{}
	for round := 0; round < 40; round++ {
		_, authority, _ := newTestAuthority(t)
		journal, err := authority.journal()
		if err != nil {
			t.Fatal(err)
		}
		base := reservationTestBase
		admission := testReservationAdmission(t, 1, 1, 1, "8.8.1.4", base)
		var reserveErr, beginErr error
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			reserveErr = retry(func() error {
				_, err := reserveDurableEgressJournal(context.Background(), journal, admission,
					func() time.Time { return base.Add(11 * time.Second) })
				return err
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			beginErr = retry(func() error {
				_, err := authority.BeginRuntimeMaintenance(admission.runtime.ID)
				return err
			})
		}()
		close(start)
		wg.Wait()

		items, err := authority.List()
		if err != nil {
			t.Fatal(err)
		}
		pending, err := authority.RuntimeMaintenance()
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case reserveErr == nil && errors.Is(beginErr, ErrRuntimeReservationsHeld) && len(items) == 1 && pending == nil:
			outcomes["reserve"]++
		case beginErr == nil && errors.Is(reserveErr, ErrRuntimeMaintenancePending) && len(items) == 0 && pending != nil:
			outcomes["maintenance"]++
		default:
			t.Fatalf("round %d: reserve %v, begin %v, holds %d, fence %+v", round, reserveErr, beginErr, len(items), pending)
		}
	}
	t.Log(outcomes)
}

func TestResumeRefusesAHoldAnOlderControllerCommitted(t *testing.T) {
	_, authority, _ := newTestAuthority(t)
	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}
	hold := reserveTestHold(t, journal, 1)
	info := authority.Info()
	ticket := MaintenanceTicket{Version: maintenanceVersion, ID: "maintenance_" + strings.Repeat("1", 32),
		RuntimeID: hold.Owner.RuntimeID, AuthorityID: info.ID, PublicKeySHA256: info.PublicKeySHA256}
	writeTestFile(t, fencePath(journal), mustJSON(t, ticket))

	if _, err := authority.PendingRuntimeMaintenance(hold.Owner.RuntimeID); !errors.Is(err, ErrRuntimeReservationsHeld) {
		t.Fatalf("resume over a hold: %v", err)
	}
	if pending, err := authority.RuntimeMaintenance(); err != nil || pending == nil || *pending != ticket {
		t.Fatalf("status: %+v, %v", pending, err)
	}
}
