package control

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

var (
	// ErrProfileSupervised: another process, the app or serve-endpoint -recover, holds the profile's
	// recovery lock.
	ErrProfileSupervised = errors.New("another process (the app or serve-endpoint -recover) supervises this profile")

	// ErrProfileBindingBusy: another create-lab or unbind-profile of this profile is running.
	ErrProfileBindingBusy = errors.New("another create-lab or unbind-profile of this profile is running")
)

// lockNamedFile opens path, creating it if needed, and takes its exclusive OS lock without waiting:
// ErrReservationBusy (wrapped) while another handle holds it. Closing the file, or the process
// exiting, releases the lock; the file itself stays.
func lockNamedFile(path string) (*os.File, error) {
	file, err := openLockedReservationFile(path, false, false)
	if errors.Is(err, os.ErrNotExist) {
		file, err = openLockedReservationFile(path, true, false)

		if errors.Is(err, os.ErrExist) {
			file, err = openLockedReservationFile(path, false, false)
		}
	}

	return file, err
}

// lockNamedFileWithin retries lockNamedFile every poll until wait has passed, and then reports the
// wrapped ErrReservationBusy.
func lockNamedFileWithin(path string, wait, poll time.Duration) (*os.File, error) {
	deadline := time.Now().Add(wait)

	for {
		file, err := lockNamedFile(path)
		if !errors.Is(err, ErrReservationBusy) || !time.Now().Before(deadline) {
			return file, err
		}

		time.Sleep(poll)
	}
}

// profileLockWait covers Windows releasing a closed handle's lock a moment late, so that a supervisor
// restarted at once is not refused by its own predecessor.
var profileLockWait = 2 * time.Second

// LockProfileRecovery makes the calling process the only automatic recovery of profileID's route,
// until the file is closed or the process exits. Two supervisors of one profile would race to
// release, delete and recreate the same route. root is the reservation authority's folder: the holds
// live there whatever data folder a process uses.
func LockProfileRecovery(root, profileID string) (*os.File, error) {
	if !ValidProfileID(profileID) {
		return nil, ErrValidation
	}

	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}

	file, err := lockNamedFileWithin(filepath.Join(root, "recover-"+profileID+".lock"), profileLockWait, 50*time.Millisecond)
	if errors.Is(err, ErrReservationBusy) {
		return nil, ErrProfileSupervised
	}

	return file, err
}

// LockProfileBinding makes the calling process the only one changing profileID's runtime binding
// around a helper call, until the file is closed or the process exits. create-lab binds the profile
// before it asks the helper and records the lab after; unbind-profile asks the helper before it
// removes the binding; verify-lab may write the record back after its helper call. Run together,
// an unbind between create-lab's two updates was undone by the second. It waits up to wait, or
// until ctx ends, for another holder. dataDir is the folder of runtimes.json.
func LockProfileBinding(ctx context.Context, dataDir, profileID string, wait time.Duration) (*os.File, error) {
	if !ValidProfileID(profileID) {
		return nil, ErrValidation
	}

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}

	path := filepath.Join(dataDir, "binding-"+profileID+".lock")
	deadline := time.Now().Add(wait)

	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrProfileBindingBusy, err)
		}

		file, err := lockNamedFile(path)
		if !errors.Is(err, ErrReservationBusy) {
			return file, err
		}

		left := time.Until(deadline)
		if left <= 0 {
			return nil, ErrProfileBindingBusy
		}

		// A canceled context is seen at the top of the next round.
		time.Sleep(min(left, 50*time.Millisecond))
	}
}
