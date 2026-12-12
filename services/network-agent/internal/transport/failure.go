package transport

import (
	"context"
)

// FailureClass is the kind of a transport error (K.F.03), ordered from the least to the most cautious.
type FailureClass uint8

const (
	FailureNone FailureClass = iota
	FailureCancellation
	FailureDeadline
	FailureConfiguration
	FailureStartup
	FailureVerification
	FailureResourceConflict
	FailureUnhealthy
	FailureUnavailable
	FailureUnknown
	FailureOwnership
	FailureRetirement
)

// FailureAction is what the route does about a failure. ActionNone concludes nothing about the
// resources: they keep their last proven state.
type FailureAction uint8

const (
	ActionNone FailureAction = iota
	ActionRollback
	ActionFault
	ActionQuarantine
	ActionRefuse
	ActionKeepReservation
)

var failureClasses = []struct {
	err   error
	class FailureClass
}{
	{ErrTransportRetirementUnconfirmed, FailureRetirement},
	{ErrOwnershipMismatch, FailureOwnership},
	{ErrTransportInventoryUnknown, FailureUnknown},
	{ErrTransportUnavailable, FailureUnavailable},
	{ErrTransportUnhealthy, FailureUnhealthy},
	{ErrSlotOccupied, FailureResourceConflict},
	{ErrTransportVerify, FailureVerification},
	{ErrTransportPrepare, FailureStartup},
	{ErrTransportStart, FailureStartup},
	{ErrUnsupportedAdapter, FailureConfiguration},
	{ErrUnsupportedRole, FailureConfiguration},
	{ErrInvalidConfig, FailureConfiguration},
	{ErrInvalidRoutePlan, FailureConfiguration},
	{context.DeadlineExceeded, FailureDeadline},
	{context.Canceled, FailureCancellation},
}

// ClassifyFailure classifies err by its most cautious part, through wrapping and errors.Join: an
// unconfirmed retirement keeps the reservation whatever it is joined with, and a part it does not know
// makes the whole error Unknown.
func ClassifyFailure(err error) FailureClass {
	if err == nil {
		return FailureNone
	}
	class := FailureNone
	for _, f := range failureClasses {
		if is(err, f.err) {
			class = max(class, f.class)
		}
	}
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		for _, part := range e.Unwrap() {
			class = max(class, ClassifyFailure(part))
		}
	case interface{ Unwrap() error }:
		class = max(class, ClassifyFailure(e.Unwrap()))
	}
	if class == FailureNone {
		return FailureUnknown
	}
	return class
}

// is is errors.Is on err alone, without what it wraps.
func is(err, target error) bool {
	if x, ok := err.(interface{ Is(error) bool }); ok && x.Is(target) {
		return true
	}
	return err == target
}

// Action is the handling of c; a class without one is quarantined.
func (c FailureClass) Action() FailureAction {
	switch c {
	case FailureNone, FailureCancellation, FailureDeadline:
		return ActionNone
	case FailureStartup, FailureVerification:
		return ActionRollback
	case FailureUnhealthy, FailureUnavailable:
		return ActionFault
	case FailureConfiguration, FailureResourceConflict:
		return ActionRefuse
	case FailureRetirement:
		return ActionKeepReservation
	}
	return ActionQuarantine
}
