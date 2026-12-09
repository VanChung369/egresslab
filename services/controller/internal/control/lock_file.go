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
	ErrProfileSupervised = errors.New("another process (the app or serve-endpoint -recover) supervises this profile")

	ErrProfileBindingBusy = errors.New("another create-lab or unbind-profile of this profile is running")
)

// lockNamedFile does not wait: ErrReservationBusy (wrapped) while another handle holds the lock.
// Closing the file, or the process exiting, releases the lock; the file itself stays.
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

func lockNamedFileWithin(path string, wait, poll time.Duration) (*os.File, error) {
	return lockNamedFileContext(context.Background(), path, wait, poll)
}

func lockNamedFileContext(ctx context.Context, path string, wait, poll time.Duration) (*os.File, error) {
	deadline := time.Now().Add(wait)
	var contention error

	for {
		if err := ctx.Err(); err != nil {
			return nil, errors.Join(contention, err)
		}
		file, err := lockNamedFile(path)
		if !errors.Is(err, ErrReservationBusy) || !time.Now().Before(deadline) {
			return file, err
		}
		contention = err

		timer := time.NewTimer(min(poll, time.Until(deadline)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, errors.Join(contention, ctx.Err())
		case <-timer.C:
		}
	}
}

// ProfileLockWait covers Windows releasing a closed handle's lock a moment late, so that a supervisor
// restarted at once is not refused by its own predecessor. Tests shorten it in TestMain.
var ProfileLockWait = 2 * time.Second

var profileLockPoll = 50 * time.Millisecond

// LockProfileRecovery: two supervisors of one profile would race to release, delete and recreate
// the same route. root is the reservation authority's folder: the holds live there whatever data
// folder a process uses.
func LockProfileRecovery(root, profileID string) (*os.File, error) {
	if !ValidProfileID(profileID) {
		return nil, ErrValidation
	}

	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}

	file, err := lockNamedFileWithin(filepath.Join(root, "recover-"+profileID+".lock"), ProfileLockWait, profileLockPoll)
	if errors.Is(err, ErrReservationBusy) {
		return nil, ErrProfileSupervised
	}

	return file, err
}

// LockProfileBinding serializes changes to profileID's runtime binding around a helper call:
// create-lab binds the profile before it asks the helper and records the lab after, and without the
// lock an unbind between the two updates was undone by the second. dataDir is the folder of
// runtimes.json.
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

		timer := time.NewTimer(min(left, profileLockPoll))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("%w: %w", ErrProfileBindingBusy, ctx.Err())
		case <-timer.C:
		}
	}
}
