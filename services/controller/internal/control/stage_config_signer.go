package control

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"
)

// LabStageConfigOp stages, for a profile without a lab, the exact config bytes whose SHA-256 it signs.
const LabStageConfigOp = "StageWireGuardConfigV1"

// LabStageConfigInterface is the first helper interface level that answers LabStageConfigOp.
const LabStageConfigInterface = 2

// MaxWireGuardConfigBytes is the helper's bound on one staged config.
const MaxWireGuardConfigBytes = 16 * 1024

func WireGuardConfigSHA256(config []byte) string {
	sum := sha256.Sum256(config)
	return hex.EncodeToString(sum[:])
}

func MintStageConfig(signer LabSigner, profile RoutingProfile, config []byte, info LabHelperInfo, now time.Time) (LabCapability, error) {
	if !ValidProfileID(profile.ID) ||
		!profile.UniqueIPRequired ||
		!profile.KillSwitchRequired ||
		profile.Status != ProfileUnconfigured ||
		profile.TunnelID != "" ||
		!profile.SingleHop() {
		return LabCapability{}, errors.New("profile does not satisfy sealed lab policy")
	}

	if len(config) == 0 || len(config) > MaxWireGuardConfigBytes {
		return LabCapability{}, errors.New("WireGuard config missing or larger than 16 KiB")
	}

	intent := LabIntent{Operation: LabStageConfigOp, ProfileID: profile.ID, ConfigSHA256: WireGuardConfigSHA256(config)}

	return mintLabCapability(signer, intent, info, now)
}
