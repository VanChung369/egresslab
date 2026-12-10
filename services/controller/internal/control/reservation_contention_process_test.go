//go:build windows || linux || darwin

package control

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const contentionCommitted = "contention-committed"

var contentionModes = []string{"contend-same-profile", "contend-distinct", "contend-list", "contend-init",
	"commit-then-die-reserve", "commit-then-die-release"}

// runContentionChild runs one contender at the same barrier as runAuthorityRaceChild. A
// commit-then-die child commits, says so without its result, and waits to be killed.
func runContentionChild(t *testing.T, mode, dir string) {
	t.Helper()

	number, err := strconv.Atoi(os.Getenv(reservationChildNumberEnv))
	if err != nil || number <= 0 {
		t.Fatal("invalid child number")
	}

	operation := contentionOperation(t, mode, dir, number)

	fmt.Println(authorityRaceReady)

	stdin := bufio.NewReader(os.Stdin)
	if line, err := stdin.ReadString('\n'); err != nil || line != "go\n" {
		t.Fatal("invalid process barrier")
	}

	result, err := operation()

	if strings.HasPrefix(mode, "commit-then-die") {
		if err != nil {
			t.Fatal(err)
		}

		fmt.Println(contentionCommitted)
		_, _ = io.Copy(io.Discard, stdin)
		t.Fatal("not killed after its commit")
	}

	switch {
	case err == nil:
	case errors.Is(err, ErrReservationBusy):
		result = "busy"
	case errors.Is(err, ErrReservationProfileHeld):
		result = "profile-held"
	case errors.Is(err, ErrReservationAuthorityExists):
		result = "exists"
	default:
		t.Fatalf("unexpected contention result: %v", err)
	}

	fmt.Println(authorityRaceResult + result)
}

func contentionOperation(t *testing.T, mode, dir string, number int) func() (string, error) {
	t.Helper()

	if mode == "contend-init" {
		return func() (string, error) {
			_, err := InitializeReservationAuthority(dir, newSeedSigner())
			return "initialized", err
		}
	}

	signer := newSeedSigner()

	authority, err := OpenReservationAuthority(dir, signer)
	if err != nil {
		t.Fatal(err)
	}

	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}

	now := reservationTestBase.Add(3 * time.Minute)
	clock := func() time.Time { return now }

	reserve := func(profile int) func() (string, error) {
		ip := fmt.Sprintf("8.8.%d.%d", number, number)
		admission := testReservationAdmission(t, profile, number, number, ip, now.Add(-11*time.Second))

		return func() (string, error) {
			_, err := reserveDurableEgressJournal(context.Background(), journal, admission, clock)
			return "granted", err
		}
	}

	switch mode {
	case "contend-same-profile":
		return reserve(1)

	case "contend-distinct", "commit-then-die-reserve":
		return reserve(number)

	case "contend-list":
		return func() (string, error) {
			items, err := authority.List()
			return fmt.Sprintf("listed-%d", len(items)), err
		}

	case "commit-then-die-release":
		items, err := authority.List()
		if err != nil || len(items) != 1 {
			t.Fatalf("missing original hold: %v", err)
		}

		candidate := testReservationAdmission(t, 1, 1, 1, "8.8.4.4", reservationTestBase)
		admission := releaseAdmissionFor(t, authority.Info(), signer, items[0], candidate, now.Add(-41*time.Second))

		return func() (string, error) {
			_, err := releaseDurableEgressJournal(context.Background(), journal, admission, clock)
			return "released", err
		}
	}

	t.Fatal("unknown contention mode")
	return nil
}

// requireAlone runs request again with nothing contending and requires want: a busy loser proves the
// lock, not the ownership rule.
func requireAlone(t *testing.T, dir string, request authorityRaceRequest, want string) {
	t.Helper()

	if got := runAuthorityRace(t, dir, request)[0]; got != want {
		t.Fatalf("%s %d alone: %s, want %s", request.mode, request.number, got, want)
	}
}

func TestContendedReservationsKeepOneHoldPerProfile(t *testing.T) {
	dir, authority, _ := newTestAuthority(t)

	requests := []authorityRaceRequest{{mode: "contend-same-profile", number: 1}, {mode: "contend-same-profile", number: 2}}
	results := runAuthorityRace(t, dir, requests...)

	winner := -1
	for i, result := range results {
		switch result {
		case "granted":
			if winner >= 0 {
				t.Fatal("one profile held twice")
			}
			winner = i
		case "busy", "profile-held":
		default:
			t.Fatalf("unexpected outcome %s", result)
		}
	}

	if winner < 0 {
		t.Fatalf("nothing granted: %v", results)
	}

	requireAlone(t, dir, requests[1-winner], "profile-held")

	if items, err := authority.List(); err != nil || len(items) != 1 || items[0].Owner.RuntimeID != testRuntimeID(winner+1) {
		t.Fatalf("holds %v %v", items, err)
	}
}

func TestContendedReservationsOfDistinctOwnersAllHold(t *testing.T) {
	dir, authority, _ := newTestAuthority(t)

	requests := []authorityRaceRequest{{mode: "contend-distinct", number: 1}, {mode: "contend-distinct", number: 2},
		{mode: "contend-distinct", number: 3}}

	for i, result := range runAuthorityRace(t, dir, requests...) {
		switch result {
		case "granted":
		case "busy":
			requireAlone(t, dir, requests[i], "granted")
		default:
			t.Fatalf("unexpected outcome %s", result)
		}
	}

	if items, err := authority.List(); err != nil || len(items) != len(requests) {
		t.Fatalf("holds %v %v", items, err)
	}
}

// Readers released with a writer see the journal before or after its frame, never part of it: a
// partial frame fails the reader's child. The barrier does not force an overlap; a reader refused
// while another process holds the lock is TestReservationJournalProcessLockRecovery.
func TestReadersAndWritersNeverMeetInAFrame(t *testing.T) {
	dir, authority, _ := newTestAuthority(t)

	const rounds = 6

	for round := 1; round <= rounds; round++ {
		writer := authorityRaceRequest{mode: "contend-distinct", number: round}
		reader := authorityRaceRequest{mode: "contend-list", number: 1}

		// The barrier is released in request order: the writer goes first in odd rounds.
		requests := []authorityRaceRequest{writer, reader, reader}
		if round%2 == 0 {
			requests = []authorityRaceRequest{reader, reader, writer}
		}

		for i, result := range runAuthorityRace(t, dir, requests...) {
			switch {
			case requests[i] == writer && result == "busy":
				requireAlone(t, dir, writer, "granted")
			case requests[i] == writer && result != "granted":
				t.Fatalf("round %d: the writer got %s", round, result)
			case requests[i] == reader && result != "busy" && result != fmt.Sprintf("listed-%d", round-1) &&
				result != fmt.Sprintf("listed-%d", round):
				t.Fatalf("round %d: a reader saw %s", round, result)
			}
		}
	}

	if items, err := authority.List(); err != nil || len(items) != rounds {
		t.Fatalf("holds %v %v", items, err)
	}
}

func TestAuthorityInitializerProcessesMakeOne(t *testing.T) {
	dir := t.TempDir()

	initialized := 0
	for _, result := range runAuthorityRace(t, dir, authorityRaceRequest{mode: "contend-init", number: 1},
		authorityRaceRequest{mode: "contend-init", number: 2}, authorityRaceRequest{mode: "contend-init", number: 3}) {
		switch result {
		case "initialized":
			initialized++
		case "exists", "busy":
		default:
			t.Fatalf("unexpected outcome %s", result)
		}
	}

	if initialized != 1 {
		t.Fatalf("%d authorities initialized", initialized)
	}

	authority, err := OpenReservationAuthority(dir, newSeedSigner())
	if err != nil {
		t.Fatal(err)
	}

	if items, err := authority.List(); err != nil || len(items) != 0 {
		t.Fatalf("holds %v %v", items, err)
	}
}

// killAfterCommit lets a child commit, then kills it before any answer: the journal alone tells.
func killAfterCommit(t *testing.T, dir, mode string) {
	t.Helper()

	child := startAuthorityRace(t, dir, authorityRaceRequest{mode: mode, number: 1}).children[0]

	if _, err := io.WriteString(child.stdin, "go\n"); err != nil {
		t.Fatal(err)
	}

	for {
		line, err := child.stdout.ReadString('\n')
		if err != nil {
			t.Fatalf("child ended before its commit: %v %s", err, line)
		}

		if strings.TrimSpace(line) == contentionCommitted {
			break
		}
	}

	if err := child.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}

	_ = child.cmd.Wait()
	child.waited = true

	waitForAuthorityUnlock(t, dir)
}

func TestCommittedOutcomeOutlivesAKilledController(t *testing.T) {
	t.Run("hold", func(t *testing.T) {
		dir, authority, _ := newTestAuthority(t)
		killAfterCommit(t, dir, "commit-then-die-reserve")

		if items, err := authority.List(); err != nil || len(items) != 1 || items[0].Owner.RuntimeID != testRuntimeID(1) {
			t.Fatalf("holds %v %v", items, err)
		}
	})

	t.Run("release", func(t *testing.T) {
		f := newReleaseTestFixture(t)
		killAfterCommit(t, f.dir, "commit-then-die-release")

		if items, err := f.authority.List(); err != nil || len(items) != 0 {
			t.Fatalf("holds %v %v", items, err)
		}

		if _, err := f.release(); !errors.Is(err, ErrReservationNotFound) {
			t.Fatalf("a second release: %v", err)
		}
	})
}
