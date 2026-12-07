package helperauth

// NewRouteProbeIntent binds combined verification to a profile, lab and route generation.
func NewRouteProbeIntent(profileID, namespace, identPin, generation string) (Intent, error) {
	intent := Intent{
		Operation:        OpPermitRouteProbe,
		ProfileID:        profileID,
		Namespace:        namespace,
		ProbeIPv4:        identPin,
		TunnelGeneration: generation,
	}
	if err := validateIntent(intent); err != nil {
		return Intent{}, err
	}
	return intent, nil
}
