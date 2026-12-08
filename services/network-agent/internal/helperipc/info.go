package helperipc

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const OpHelperInfo = "HelperInfo"

// HelperInterface is the level of the operations a controller may call: raise it with each one a
// controller starts to need. 1 adds LeaseInfo; a helper that reports none predates it. 2 adds
// StageWireGuardConfigV1. 3 adds role-bound stages and ConnectRouteV1. 4 adds combined probe
// discovery, evidence, and candidate admission for a provisioned route backend. 5 adds
// Double-hop lease preparation and monitoring when the route monitor is also provisioned.
const (
	HelperInterface       = 3
	RouteProbeInterface   = 4
	RouteMonitorInterface = 5
	RouteTrafficInterface = 6
)

var runtimeIDPattern = regexp.MustCompile(`^runtime_[0-9a-f]{32}$`)

func ValidRuntimeID(id string) bool { return runtimeIDPattern.MatchString(id) }

// HelperInfo is public metadata only. AuthorizationConfigured means a public key is loaded, not that
// every capability will be accepted. RuntimeID names the Linux installation, not the process; cloned
// images share it. None of it is authenticated: the controller compares it with what it pinned.
type HelperInfo struct {
	AuthorizationConfigured bool   `json:"authorization_configured"`
	HelperID                string `json:"helper_id,omitempty"`
	PublicKeySHA256         string `json:"public_key_sha256,omitempty"`
	RuntimeID               string `json:"runtime_id,omitempty"`
	Interface               int    `json:"interface,omitempty"`
}

func (i *HelperInfo) valid() bool {
	if i == nil || i.Interface < 0 || (i.RuntimeID != "" && !ValidRuntimeID(i.RuntimeID)) {
		return false
	}

	if !i.AuthorizationConfigured {
		return i.HelperID == "" && i.PublicKeySHA256 == ""
	}

	digest, err := hex.DecodeString(i.PublicKeySHA256)

	return helperauth.ValidHelperID(i.HelperID) &&
		err == nil &&
		len(digest) == sha256.Size &&
		hex.EncodeToString(digest) == i.PublicKeySHA256
}
