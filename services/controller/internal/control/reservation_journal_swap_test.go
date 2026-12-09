//go:build linux || darwin

package control

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestReservationJournalRefusesAFileSwappedByRenameWhileLocking(t *testing.T) {
	dir := newTestReservationJournal(t)
	path := filepath.Join(dir, reservationJournalFile)
	original, replacement, swap := filepath.Join(dir, "original"), filepath.Join(dir, "replacement"), filepath.Join(dir, "swap")

	if err := os.Link(path, original); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(replacement, []byte(reservationJournalMagic), 0o600); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var swapper sync.WaitGroup

	swapper.Go(func() {
		for next := replacement; ; {
			select {
			case <-stop:
				return
			default:
			}

			if err := os.Link(next, swap); err != nil {
				t.Error(err)
				return
			}

			if err := os.Rename(swap, path); err != nil {
				t.Error(err)
				return
			}

			if next == replacement {
				next = original
			} else {
				next = replacement
			}
		}
	})

	refused, opened := false, 0

	for deadline := time.Now().Add(20 * time.Second); !refused && time.Now().Before(deadline); {
		file, err := openLockedReservationJournal(path, false)

		switch {
		case err == nil:
			opened++
			_ = file.Close()
		case err == ErrReservationUnavailable:
			refused = true
		default:
			close(stop)
			swapper.Wait()
			t.Fatalf("unexpected refusal: %v", err)
		}
	}

	close(stop)
	swapper.Wait()

	if !refused {
		t.Fatalf("a journal renamed over while it was being locked was never refused (%d opens)", opened)
	}

	for _, name := range []string{original, replacement} {
		file, err := openLockedReservationJournal(name, false)
		if err != nil {
			t.Fatalf("a refused open kept its lock on %s: %v", filepath.Base(name), err)
		}

		_ = file.Close()
	}
}
