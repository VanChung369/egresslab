package labops

import (
	"errors"
	"fmt"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type RuntimeStatusReport struct {
	labruntime.Status
	Capabilities *labruntime.Capabilities `json:"capabilities,omitempty"`
}

func (s *Session) RuntimeStatus() (RuntimeStatusReport, error) {
	status, err := s.Provider.Status(s.Ctx)
	if err != nil {
		return RuntimeStatusReport{}, err
	}

	report := RuntimeStatusReport{Status: status}

	if status.Reachable {
		caps, err := s.Provider.Capabilities(s.Ctx)
		if err != nil {
			return RuntimeStatusReport{}, err
		}
		report.Capabilities = &caps
	}

	return report, nil
}

const wslProvider = "wsl"

func (s *Session) defaultWSL() bool {
	return s.Provider.Kind() == wslProvider && s.Provider.Target() == ""
}

func (s *Session) TrustRuntime() (control.TrustedRuntime, error) {
	if s.defaultWSL() {
		return control.TrustedRuntime{}, labruntime.Errorf(labruntime.CodeInvalidRequest,
			"trust-runtime needs -wsl-distro: the default WSL distribution can change")
	}

	info, err := s.Provider.Transport().HelperInfo(s.Ctx)
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	keys, err := s.OpenKeys(s.DataDir)
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	public, err := keys.PublicKey()
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	fingerprint := control.LabPublicKeySHA256(public)

	if !info.AuthorizationConfigured || info.PublicKeySHA256 != fingerprint {
		return control.TrustedRuntime{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper does not hold this controller's public key")
	}

	if info.RuntimeID == "" {
		return control.TrustedRuntime{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper reports no runtime ID (it needs /etc/machine-id)")
	}

	return s.storeTrustedRuntime(control.TrustedRuntime{
		ID:              info.RuntimeID,
		Provider:        s.Provider.Kind(),
		Target:          s.Provider.Target(),
		PublicKeySHA256: fingerprint,
		TrustedAt:       s.Now().UTC(),
	})
}

func (s *Session) storeTrustedRuntime(rt control.TrustedRuntime) (control.TrustedRuntime, error) {
	state, err := control.UpdateRuntimeState(s.DataDir, func(state *control.RuntimeState) error {
		if err := state.Trust(rt); err != nil {
			return labruntime.Errorf(labruntime.CodeRuntimeUntrusted, err.Error())
		}

		return nil
	})
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	trusted, _ := state.RuntimeFor(rt.Provider, rt.Target)

	return trusted, nil
}

const (
	// CodeRuntimeInUse: a profile is still bound to the runtime.
	CodeRuntimeInUse = "RUNTIME_IN_USE"
	// CodeRuntimeReservationHeld: the journal holds an address for the runtime.
	CodeRuntimeReservationHeld = "RUNTIME_RESERVATION_HELD"

	RuntimeAbandoned = "abandoned"
)

type untrustMode struct {
	requireUnused bool
	keepHolds     bool
	untrustedCode string
}

func (s *Session) UntrustUnusedRuntime(id string) (*control.RuntimeState, error) {
	state, _, _, err := s.untrustRuntimeChecked(id, untrustMode{requireUnused: true, untrustedCode: labruntime.CodeRuntimeUntrusted})
	return state, err
}

// UntrustRuntime also drops the runtime's bindings, but never while the journal holds an address for
// it.
func (s *Session) UntrustRuntime(id string) (*control.RuntimeState, error) {
	state, _, _, err := s.untrustRuntimeChecked(id, untrustMode{untrustedCode: labruntime.CodeInvalidRequest})
	return state, err
}

type AbandonResult struct {
	RuntimeID        string                      `json:"runtime_id"`
	State            string                      `json:"state"`
	UnboundProfiles  []string                    `json:"unbound_profiles"`
	KeptReservations []control.EgressReservation `json:"kept_reservations"`
}

// AbandonRuntime gives up a runtime that is gone for good, holds and all: the journal is not touched,
// so its addresses stay held. Trusting the same runtime again makes them releasable.
func (s *Session) AbandonRuntime(id string) (AbandonResult, error) {
	_, unbound, kept, err := s.untrustRuntimeChecked(id, untrustMode{keepHolds: true, untrustedCode: labruntime.CodeInvalidRequest})
	if err != nil {
		return AbandonResult{}, err
	}

	return AbandonResult{RuntimeID: id, State: RuntimeAbandoned, UnboundProfiles: unbound, KeptReservations: kept}, nil
}

// untrustRuntimeChecked changes runtimes.json while holding the journal's shared lock, the order a
// reservation commit takes them in: a hold committed first is seen here, and a commit after it finds
// the runtime gone. A journal that cannot be read refuses, and nothing is retired.
func (s *Session) untrustRuntimeChecked(id string, mode untrustMode) (*control.RuntimeState, []string,
	[]control.EgressReservation, error) {
	if !control.ValidRuntimeID(id) {
		return nil, nil, nil, labruntime.Errorf(mode.untrustedCode, fmt.Sprintf("runtime %s is not trusted", id))
	}

	unbound := []string{}
	remove := func(state *control.RuntimeState) error {
		for _, b := range state.Bindings {
			if b.RuntimeID != id {
				continue
			}
			if mode.requireUnused {
				return labruntime.Errorf(CodeRuntimeInUse, fmt.Sprintf("profile %s is bound to the runtime; unbind it first", b.ProfileID))
			}
			unbound = append(unbound, b.ProfileID)
		}

		if err := state.Untrust(id); err != nil {
			return labruntime.Errorf(mode.untrustedCode, err.Error())
		}

		return nil
	}

	if s.ReservationRoot == nil {
		return nil, nil, nil, ReservationError(control.ErrReservationUnavailable)
	}

	root, err := s.ReservationRoot()
	if err != nil {
		return nil, nil, nil, ReservationError(errors.Join(control.ErrReservationUnavailable, err))
	}

	absent, err := control.ReservationAuthorityAbsent(root)
	if err != nil {
		return nil, nil, nil, ReservationError(err)
	}

	// A runtime trusted before any authority existed holds nothing. An authority initialized meanwhile
	// is caught under the lock; a commit after that still meets the runtime check.
	if absent {
		state, err := control.UpdateRuntimeState(s.DataDir, func(state *control.RuntimeState) error {
			stillAbsent, err := control.ReservationAuthorityAbsent(root)
			if err != nil {
				return ReservationError(err)
			}

			if !stillAbsent {
				return ReservationError(control.ErrReservationBusy)
			}

			return remove(state)
		})
		if err != nil {
			return nil, nil, nil, err
		}

		return state, unbound, []control.EgressReservation{}, nil
	}

	authority, _, err := s.OpenReservationAuthority()
	if err != nil {
		return nil, nil, nil, err
	}

	var result *control.RuntimeState
	var kept []control.EgressReservation

	err = authority.WithRuntimeHolds(id, func(held []control.EgressReservation) error {
		if len(held) > 0 && !mode.keepHolds {
			return control.ErrRuntimeReservationsHeld
		}

		var updateErr error
		result, updateErr = control.UpdateRuntimeState(s.DataDir, remove)
		kept = held

		return updateErr
	})

	if errors.Is(err, control.ErrRuntimeReservationsHeld) {
		return nil, nil, nil, labruntime.Errorf(CodeRuntimeReservationHeld, "the journal holds an address for the runtime; "+
			"release-egress or recover-egress it first, or abandon-runtime if the runtime is gone for good")
	}

	if err != nil {
		return nil, nil, nil, ReservationError(err)
	}

	return result, unbound, kept, nil
}
