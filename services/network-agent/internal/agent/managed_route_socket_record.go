package agent

import (
	"errors"
	"regexp"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const routeSocketMarkerVersion = 3

var (
	errRouteSocketRecord     = errors.New("invalid route socket observation record")
	routeSocketBootIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

type socketNamespaceInode struct {
	Dev uint64 `json:"dev"`
	Ino uint64 `json:"ino"`
}

// routeSocketRecord preserves diagnostic evidence for a live route generation. Authorization and
// retirement require their own evidence.
type routeSocketRecord struct {
	Generation string `json:"generation"`
	BootID     string `json:"boot_id"`

	Lab string `json:"lab"`
	Hop string `json:"hop"`

	RootIdentity socketNamespaceInode `json:"root_identity"`
	LabIdentity  netnsIdentity        `json:"lab_identity"`
	HopIdentity  netnsIdentity        `json:"hop_identity"`

	EntryPort uint16 `json:"entry_port"`
	ExitPort  uint16 `json:"exit_port"`
}

func (r routeSocketRecord) valid() bool {
	if !helperauth.ValidTunnelGeneration(r.Generation) || !routeSocketBootIDPattern.MatchString(r.BootID) {
		return false
	}
	hop, err := hopNamespaceFor(r.Lab)
	if err != nil || hop != r.Hop {
		return false
	}
	if r.RootIdentity.Ino == 0 || !r.LabIdentity.valid() || !r.HopIdentity.valid() {
		return false
	}

	lab := socketNamespaceInode{Dev: r.LabIdentity.Dev, Ino: r.LabIdentity.Ino}
	hopID := socketNamespaceInode{Dev: r.HopIdentity.Dev, Ino: r.HopIdentity.Ino}
	if lab == hopID || lab == r.RootIdentity || hopID == r.RootIdentity ||
		r.LabIdentity.NSID == r.HopIdentity.NSID || r.LabIdentity.Token == r.HopIdentity.Token {
		return false
	}

	return r.EntryPort != 0 && r.ExitPort != 0 && r.EntryPort != r.ExitPort
}

func (r routeSocketRecord) validForMarker(marker labMarker) bool {
	return r.valid() && marker.Name == r.Lab && marker.Identity != nil && *marker.Identity == r.LabIdentity
}

func sameRouteSocketRecord(a, b *routeSocketRecord) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
