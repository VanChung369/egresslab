package control

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

// ErrProfileSupervised: another serve-endpoint process already recovers this profile's route.
var ErrProfileSupervised = errors.New("another serve-endpoint -recover already supervises this profile")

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
