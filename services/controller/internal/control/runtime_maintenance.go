package control

import "errors"

var ErrRuntimeReservationsHeld = errors.New("runtime still has active egress reservations")

// WithRuntimeMaintenance keeps the verified reservation journal readable but blocks
// commits until the synchronous maintenance command returns.
func (a *ReservationAuthority) WithRuntimeMaintenance(runtimeID string, run func() error) error {
	if !ValidRuntimeID(runtimeID) || run == nil {
		return ErrValidation
	}
	journal, err := a.journal()
	if err != nil {
		return err
	}
	handle, err := journal.lock(true)
	if err != nil {
		return err
	}
	defer handle.Close()
	state, err := journal.read(handle.File)
	if err != nil {
		return err
	}
	for _, hold := range state.registry.snapshot() {
		if hold.Owner.RuntimeID == runtimeID {
			return ErrRuntimeReservationsHeld
		}
	}
	return run()
}
