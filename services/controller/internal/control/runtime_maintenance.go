package control

import "errors"

var ErrRuntimeReservationsHeld = errors.New("runtime still has active egress reservations")

// WithRuntimeHolds runs with the verified journal's shared lock held: run sees runtimeID's holds, and
// no reservation commits until it returns. A runtime under maintenance is refused.
func (a *ReservationAuthority) WithRuntimeHolds(runtimeID string, run func([]EgressReservation) error) error {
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
	if err := refuseMaintainedRuntime(journal, runtimeID); err != nil {
		return err
	}
	held := []EgressReservation{}
	for _, hold := range state.registry.snapshot() {
		if hold.Owner.RuntimeID == runtimeID {
			held = append(held, hold)
		}
	}
	return run(held)
}
