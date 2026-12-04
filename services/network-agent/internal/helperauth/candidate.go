package helperauth

// identPin is the attempt's ident.me pin, not the observed egress address, which comes only from
// the helper's evidence.
func NewReserveEgressCandidateIntent(profileID, namespace, identPin, generation, evidenceNonce string) (Intent, error) {
	intent := Intent{
		Operation:        OpReserveEgressCandidate,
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
