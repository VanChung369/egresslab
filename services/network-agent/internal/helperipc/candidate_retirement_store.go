package helperipc

import "fmt"

// retirementMu is taken after LabLifecycle.mu, never before it, and never held across kernel or
// network work. Readers get copies; every change goes through this file.

func (l *LabLifecycle) retirementAdmissionLocked(nonce string) error {
	if _, exists := l.candidateRetirements[nonce]; exists {
		return errLabAuthorization
	}

	if len(l.candidateRetirements) >= maxCandidateRetirements {
		return fmt.Errorf("%w: candidate retirement records", errLabLimit)
	}

	return nil
}

func (l *LabLifecycle) canRegisterCandidateRetirement(nonce string) error {
	l.retirementMu.RLock()
	defer l.retirementMu.RUnlock()

	return l.retirementAdmissionLocked(nonce)
}

// Checks again under the write lock, so two registrations cannot both take the last slot.
func (l *LabLifecycle) registerCandidateRetirement(candidate CandidateInfo) error {
	if !candidate.valid() {
		return errLabUncertain
	}

	l.retirementMu.Lock()
	defer l.retirementMu.Unlock()

	if err := l.retirementAdmissionLocked(candidate.ReservationNonce); err != nil {
		return err
	}

	if l.candidateRetirements == nil {
		l.candidateRetirements = make(map[string]*candidateRetirementRecord)
	}

	l.candidateRetirements[candidate.ReservationNonce] = &candidateRetirementRecord{candidate: candidate}

	return nil
}

// preparedReservationSnapshot finds the one unretired, prepared record bound to reservationID, for
// routing only: a record authorizes no traffic window. An ambiguous reservation is never chosen.
func (l *LabLifecycle) preparedReservationSnapshot(reservationID string) (*candidateRetirementRecord, error) {
	l.retirementMu.RLock()
	defer l.retirementMu.RUnlock()

	var selected *candidateRetirementRecord

	for _, record := range l.candidateRetirements {
		if record == nil || record.retired || record.reservationID != reservationID || record.preparationNonce == "" {
			continue
		}

		if selected != nil {
			return nil, errLabUncertain
		}

		snapshot := *record
		selected = &snapshot
	}

	if selected == nil {
		return nil, errLabAuthorization
	}

	return selected, nil
}

func (l *LabLifecycle) candidateRetirementSnapshot(nonce string) *candidateRetirementRecord {
	l.retirementMu.RLock()
	defer l.retirementMu.RUnlock()

	record := l.candidateRetirements[nonce]
	if record == nil {
		return nil
	}

	snapshot := *record

	return &snapshot
}

// Compare-and-swap: refused if the record changed since before was taken. An empty preparationNonce
// is a revocation.
func (l *LabLifecycle) bindCandidateRetirement(
	before *candidateRetirementRecord,
	authorityID, reservationID, preparationNonce string,
) error {
	if before == nil || authorityID == "" || reservationID == "" {
		return errLabUncertain
	}

	l.retirementMu.Lock()
	defer l.retirementMu.Unlock()

	current := l.candidateRetirements[before.candidate.ReservationNonce]
	if current == nil || *current != *before || !current.bindingMatches(authorityID, reservationID) {
		return errLabUncertain
	}

	// One prepared, unretired record per reservation and per egress IPv4, checked and bound under the
	// same lock, so two profiles never prepare one address at once. A revocation is never refused
	// for a collision. This complements, never replaces, the controller's reservation authority.
	if preparationNonce != "" {
		if current.retired || current.preparationNonce != "" {
			return errLabUncertain
		}

		for nonce, other := range l.candidateRetirements {
			if nonce == before.candidate.ReservationNonce {
				continue
			}

			if other == nil {
				return errLabUncertain
			}

			if other.retired || other.preparationNonce == "" {
				continue
			}

			if other.reservationID == reservationID {
				return fmt.Errorf("%w: reservation already prepared", errLabAuthorization)
			}

			if other.candidate.IPv4 == current.candidate.IPv4 {
				return fmt.Errorf("%w: egress IPv4 already prepared", errLabAuthorization)
			}
		}

		current.preparationNonce = preparationNonce
	}

	current.bind(authorityID, reservationID)

	return nil
}

// Reads the stored record, not a copy taken before the cleanup.
func (l *LabLifecycle) candidateRetirementConfirmed(candidate CandidateInfo, authorityID, reservationID string) bool {
	record := l.candidateRetirementSnapshot(candidate.ReservationNonce)

	return record != nil && record.retired && record.candidate == candidate && record.authorityID == authorityID &&
		record.reservationID == reservationID
}

// Only after a confirmed cleanup. The caller holds l.mu, not retirementMu.
// retireConfirmedTunnelLocked commits a retirement once the kernel confirmed the cleanup. Under
// safety.mu's read lock, a containment and a new retirement proof never cross each other's commit.
// Lock order: safety, then the registry or the retirement store.
func (l *LabLifecycle) retireConfirmedTunnelLocked(lab LabInfo, state *profileTunnelState, generation string,
	proofAllowed bool) error {
	l.safety.mu.RLock()
	defer l.safety.mu.RUnlock()

	if l.safety.ownershipLost || l.safety.contained[lab.ProfileID] {
		return errLabUncertain
	}

	if err := l.tunnelStates.retireLocked(lab, state); err != nil {
		return err
	}

	if proofAllowed && generation != "" {
		l.markCandidateGenerationRetiredLocked(lab, generation)
	}

	return nil
}

func (l *LabLifecycle) markCandidateGenerationRetiredLocked(lab LabInfo, generation string) {
	if generation == "" {
		return
	}

	l.retirementMu.Lock()
	defer l.retirementMu.Unlock()

	for _, record := range l.candidateRetirements {
		if record == nil {
			continue
		}

		c := record.candidate

		if c.ProfileID == lab.ProfileID && c.Namespace == lab.Namespace && c.TunnelGeneration == generation {
			record.retired = true
		}
	}
}
