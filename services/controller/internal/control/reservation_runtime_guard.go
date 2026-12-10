package control

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

var (
	ErrReservationRuntimeChanged = errors.New("trusted runtime changed before reservation commit")
	ErrReservationBindingChanged = errors.New("profile binding changed before reservation commit")

	// reservationRuntimeLockWait is spent inside the exclusive journal lock, which every served
	// connection's hold lookup also needs; runtimes.json writers hold their lock for file I/O only.
	reservationRuntimeLockWait = 2 * time.Second
)

// lockReservationRuntime is taken inside the exclusive journal lock and held until the commit
// returns: an untrust (journal lock, then runtimes.lock) lands wholly before the check or after the
// hold, which it then refuses.
func lockReservationRuntime(dataDir string, admission candidateAdmission) (*os.File, error) {
	if !filepath.IsAbs(dataDir) {
		return nil, ErrReservationUnavailable
	}

	lock, err := lockRuntimeStateWithin(dataDir, reservationRuntimeLockWait)
	if err != nil {
		return nil, err
	}

	if err := verifyReservationRuntime(dataDir, admission); err != nil {
		_ = lock.Close()
		return nil, err
	}

	return lock, nil
}

// verifyReservationRuntime needs runtimes.lock held. Times are compared with Equal: JSON drops the
// monotonic reading.
func verifyReservationRuntime(dataDir string, admission candidateAdmission) error {
	state, err := LoadRuntimeState(dataDir)
	if err != nil {
		return err
	}

	expected := admission.runtime
	current, trusted := state.RuntimeFor(expected.Provider, expected.Target)
	if !trusted || current.ID != expected.ID || current.PublicKeySHA256 != expected.PublicKeySHA256 ||
		!current.TrustedAt.Equal(expected.TrustedAt) {
		return ErrReservationRuntimeChanged
	}

	want := admission.binding
	binding, bound := state.Binding(admission.profile.ID)
	if !bound || binding.ProfileID != want.ProfileID || binding.RuntimeID != want.RuntimeID ||
		binding.Namespace != want.Namespace || binding.HelperEpoch != want.HelperEpoch ||
		!binding.UpdatedAt.Equal(want.UpdatedAt) {
		return ErrReservationBindingChanged
	}

	return nil
}
