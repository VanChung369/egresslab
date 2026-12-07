package helperauth

// identPin is the attempt's ident.me pin, not the observed egress address, which comes only from
// the helper's evidence.
func NewReserveEgressCandidateIntent(profileID, namespace, identPin, generation, evidenceNonce string) (Intent, error) {
	return newCandidateIntent(OpReserveEgressCandidate, profileID, namespace, identPin, generation, evidenceNonce)
}

// NewReserveRouteEgressCandidateIntent names the combined attempt whose exit may be reserved.
func NewReserveRouteEgressCandidateIntent(profileID, namespace, identPin, generation, evidenceNonce string) (Intent, error) {
	return newCandidateIntent(OpReserveRouteEgressCandidate, profileID, namespace, identPin, generation, evidenceNonce)
}

func newCandidateIntent(operation, profileID, namespace, identPin, generation, evidenceNonce string) (Intent, error) {
	intent := Intent{
		Operation:        operation,
		ProfileID:        profileID,
		Namespace:        namespace,
		ProbeIPv4:        identPin,
		TunnelGeneration: generation,
		EvidenceNonce:    evidenceNonce,
	}

	if err := validateIntent(intent); err != nil {
		return Intent{}, err
	}

	return intent, nil
}
