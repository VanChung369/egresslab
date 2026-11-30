package helperipc

import "fmt"

// The candidate retirement records are shared by every profile. retirementMu guards them, is never
// held across a kernel or network operation, and is taken after LabLifecycle.mu, never before it.
// Readers get copies; every change goes through the methods here.

// retirementAdmissionLocked checks the nonce and the capacity. The caller holds retirementMu.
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

// registerCandidateRetirement checks the nonce and the capacity again, and inserts, in one step.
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

// candidateRetirementSnapshot returns a copy, or nil; changing it changes nothing stored.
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

// bindCandidateRetirement binds the record only if it still equals before, the copy its caller
// checked; a changed record is refused, never overwritten. A non-empty preparationNonce is a lease
// preparation, which needs an unretired record not prepared yet; an empty one is a revocation.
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

	if preparationNonce != "" {
		if current.retired || current.preparationNonce != "" {
			return errLabUncertain
		}

		current.preparationNonce = preparationNonce
	}

	current.bind(authorityID, reservationID)

	return nil
}

// candidateRetirementConfirmed reads the stored record now, not a copy taken before a cleanup.
func (l *LabLifecycle) candidateRetirementConfirmed(candidate CandidateInfo, authorityID, reservationID string) bool {
	record := l.candidateRetirementSnapshot(candidate.ReservationNonce)

	return record != nil && record.retired && record.candidate == candidate && record.authorityID == authorityID &&
		record.reservationID == reservationID
}

// Only after a confirmed cleanup of lab's tunnel. The caller must hold l.mu, not retirementMu.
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
