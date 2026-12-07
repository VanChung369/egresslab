package control

import (
	"net/netip"
	"time"
)

type LabRouteHopObservation struct {
	TunnelGeneration string                    `json:"tunnel_generation"`
	IPv4             netip.Addr                `json:"ipv4"`
	StartedAt        time.Time                 `json:"started_at"`
	FinishedAt       time.Time                 `json:"finished_at"`
	ObservedAt       time.Time                 `json:"observed_at"`
	HandshakeAt      time.Time                 `json:"handshake_at"`
	Sources          []LabMultiProbeSourceInfo `json:"sources"`
}

// LabRouteProbeInfo carries the two diagnostic observations returned by the helper.
type LabRouteProbeInfo struct {
	ProfileID        string                 `json:"profile_id"`
	Namespace        string                 `json:"namespace"`
	Topology         string                 `json:"topology"`
	TunnelGeneration string                 `json:"tunnel_generation"`
	AttemptNonce     string                 `json:"attempt_nonce"`
	Entry            LabRouteHopObservation `json:"entry"`
	Exit             LabRouteHopObservation `json:"exit"`
	ObservedAt       time.Time              `json:"observed_at"`
}

func (p LabRouteProbeInfo) validHop(hop LabRouteHopObservation, intent LabIntent, issuedAt, sentAt, receivedAt time.Time) bool {
	info := LabMultiProbeInfo{
		ProfileID: p.ProfileID, Namespace: p.Namespace, TunnelGeneration: hop.TunnelGeneration, AttemptNonce: p.AttemptNonce,
		IPv4: hop.IPv4, StartedAt: hop.StartedAt, FinishedAt: hop.FinishedAt, ObservedAt: hop.ObservedAt,
		HandshakeAt: hop.HandshakeAt, Sources: hop.Sources,
	}
	return info.Valid() && hop.TunnelGeneration == intent.TunnelGeneration &&
		info.Sources[1].DestinationIPv4.String() == intent.ProbeIPv4 &&
		info.validForTiming(issuedAt, sentAt, receivedAt)
}

// ValidForCapability independently checks both hops and binds them to the signed request.
func (p LabRouteProbeInfo) ValidForCapability(capability LabCapability, sentAt, receivedAt time.Time) bool {
	claims := capability.Claims
	intent := claims.Intent
	expected, err := NewLabRouteProbeIntent(intent.ProfileID, intent.Namespace, intent.ProbeIPv4, intent.TunnelGeneration)
	if err != nil || intent != expected || claims.Version != 1 ||
		!labHelperIDPattern.MatchString(claims.HelperID) || !labProbeNoncePattern.MatchString(claims.Nonce) ||
		p.AttemptNonce != claims.Nonce || p.ProfileID != intent.ProfileID || p.Namespace != intent.Namespace ||
		p.Topology != TopologyDoubleHop || p.TunnelGeneration != intent.TunnelGeneration ||
		claims.IssuedAt <= 0 || claims.NotAfter <= claims.IssuedAt || claims.NotAfter-claims.IssuedAt > 30 ||
		sentAt.Unix() >= claims.NotAfter {
		return false
	}
	issuedAt := time.Unix(claims.IssuedAt, 0)
	return p.validHop(p.Entry, intent, issuedAt, sentAt, receivedAt) &&
		p.validHop(p.Exit, intent, issuedAt, sentAt, receivedAt) &&
		p.Entry.IPv4 != p.Exit.IPv4 && !p.Exit.StartedAt.Before(p.Entry.FinishedAt) &&
		p.Exit.FinishedAt.Sub(p.Entry.StartedAt) <= labProbeOperation && p.ObservedAt.Equal(p.Entry.ObservedAt) &&
		stableReservationClock(sentAt, receivedAt) && candidateEvidenceFresh(sentAt, p.ObservedAt, receivedAt)
}
