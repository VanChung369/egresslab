package control

import (
	"errors"
	"os"
)

// StateCompatibility reports how this controller reads a state file, and changes nothing.
// StoredVersion is the format an older controller must read; EffectiveVersion is the one a save
// would write now. A lower EffectiveVersion never by itself allows a downgrade.
type StateCompatibility struct {
	Exists           bool `json:"exists"`
	StoredVersion    int  `json:"stored_version"`
	EffectiveVersion int  `json:"effective_version"`
	Profiles         int  `json:"profiles"`
	Endpoints        int  `json:"endpoints"`
	DoubleHop        int  `json:"double_hop"`
	PreferredRuntime int  `json:"preferred_runtime"`
	Compatible       bool `json:"compatible"`
}

func InspectStateCompatibility(path string) (StateCompatibility, error) {
	data, err := readStateFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return StateCompatibility{EffectiveVersion: 1, Compatible: true}, nil
	}
	if err != nil {
		return StateCompatibility{}, err
	}

	state, err := decodeState(path, data)
	if err != nil {
		return StateCompatibility{}, err
	}

	report := StateCompatibility{
		Exists:           true,
		StoredVersion:    state.Version,
		EffectiveVersion: stateVersion(state.Profiles),
		Profiles:         len(state.Profiles),
		Endpoints:        len(state.Endpoints),
		Compatible:       true,
	}
	for _, profile := range state.Profiles {
		if !profile.SingleHop() {
			report.DoubleHop++
		}
		if profile.PreferredRuntimeID != "" {
			report.PreferredRuntime++
		}
	}

	return report, nil
}
