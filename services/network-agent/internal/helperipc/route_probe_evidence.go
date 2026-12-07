package helperipc

import (
	"slices"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// RouteProbeInfo is diagnostic evidence for a combined observation and grants no lease or traffic.
type RouteProbeInfo struct {
	ProfileID        string `json:"profile_id"`
	Namespace        string `json:"namespace"`
	Topology         string `json:"topology"`
	TunnelGeneration string `json:"tunnel_generation"`
	AttemptNonce     string `json:"attempt_nonce"`

	Entry MultiProbeObservation `json:"entry"`
	Exit  MultiProbeObservation `json:"exit"`

	ObservedAt time.Time `json:"observed_at"`
}

func validRouteProbeIntent(intent *helperauth.Intent) bool {
	if intent == nil {
		return false
	}
	expected, err := helperauth.NewRouteProbeIntent(intent.ProfileID, intent.Namespace, intent.ProbeIPv4, intent.TunnelGeneration)
	return err == nil && *intent == expected
}

func validRouteProbeInfo(info *RouteProbeInfo, intent *helperauth.Intent) bool {
	if info == nil || !validRouteProbeIntent(intent) || info.ProfileID != intent.ProfileID ||
		info.Namespace != intent.Namespace || info.Topology != LabDoubleHop ||
		info.TunnelGeneration != intent.TunnelGeneration || !helperauth.ValidCapabilityNonce(info.AttemptNonce) ||
		info.Entry.TunnelGeneration != info.TunnelGeneration || info.Exit.TunnelGeneration != info.TunnelGeneration ||
		info.Entry.IPv4 == info.Exit.IPv4 {
		return false
	}
	entry := MultiProbeInfo{ProfileID: info.ProfileID, Namespace: info.Namespace, MultiProbeObservation: info.Entry}
	exit := MultiProbeInfo{ProfileID: info.ProfileID, Namespace: info.Namespace, MultiProbeObservation: info.Exit}
	return validMultiProbeObservation(&entry, intent) && validMultiProbeObservation(&exit, intent) &&
		!exit.StartedAt.Before(entry.FinishedAt) && exit.FinishedAt.Sub(entry.StartedAt) <= lifecycleTimeout &&
		info.ObservedAt.Equal(entry.ObservedAt)
}

// This binds the response to the request. The capability signature covers only its claims.
func validRouteProbeForCapability(info *RouteProbeInfo, intent *helperauth.Intent, capability *helperauth.SignedCapability) bool {
	if !validRouteProbeInfo(info, intent) || capability == nil {
		return false
	}
	claims := capability.Claims
	return claims.Version == helperauth.Version && helperauth.ValidHelperID(claims.HelperID) &&
		claims.Intent == *intent && info.AttemptNonce == claims.Nonce && claims.IssuedAt > 0 &&
		claims.NotAfter > claims.IssuedAt && claims.NotAfter-claims.IssuedAt <= int64(helperauth.MaxTTL/time.Second) &&
		!info.Entry.StartedAt.Before(time.Unix(claims.IssuedAt, 0).Add(-helperauth.MaxIssueSkew))
}

func validRouteProbeResponse(req Request, resp Response) bool {
	if req.Operation != helperauth.OpPermitRouteProbe || !resp.OK {
		return resp.RouteProbe == nil
	}
	return !resp.NetworkReady && resp.Probe == nil && resp.MultiProbe == nil &&
		validRouteProbeForCapability(resp.RouteProbe, req.Intent, req.Capability)
}

func routeProbeWithin(info *RouteProbeInfo, sentAt, receivedAt time.Time) bool {
	return info != nil && !receivedAt.Before(sentAt) &&
		!info.Entry.StartedAt.Before(sentAt.Add(-time.Second)) && !info.Exit.FinishedAt.After(receivedAt)
}

type verifiedRouteEvidence struct {
	intent   helperauth.Intent
	helperID string
	nonce    string
	info     RouteProbeInfo

	recordedAt time.Time
	expiresAt  time.Time
}

// The caller must have consumed the signed capability in its current helper epoch at acceptedAt.
func newVerifiedRouteEvidence(info RouteProbeInfo, capability helperauth.SignedCapability,
	acceptedAt, now time.Time,
) (*verifiedRouteEvidence, error) {
	claims := capability.Claims
	if !validRouteProbeForCapability(&info, &claims.Intent, &capability) || !evidenceClockStable(acceptedAt, now) ||
		acceptedAt.Unix() < claims.IssuedAt-int64(helperauth.MaxIssueSkew/time.Second) || acceptedAt.Unix() >= claims.NotAfter ||
		info.Entry.StartedAt.Before(acceptedAt.Add(-time.Second)) || info.Exit.FinishedAt.After(now) {
		return nil, errLabUncertain
	}
	expiresAt, err := verifiedProbeExpiry(acceptedAt, info.ObservedAt, now)
	if err != nil {
		return nil, err
	}
	info.Entry.Sources = slices.Clone(info.Entry.Sources)
	info.Exit.Sources = slices.Clone(info.Exit.Sources)
	return &verifiedRouteEvidence{
		intent:     claims.Intent,
		helperID:   claims.HelperID,
		nonce:      claims.Nonce,
		info:       info,
		recordedAt: now,
		expiresAt:  expiresAt,
	}, nil
}

func (e *verifiedRouteEvidence) fresh(now time.Time) bool {
	return e != nil && freshSince(e.recordedAt, e.info.ObservedAt, e.expiresAt, now)
}

func (e *verifiedRouteEvidence) candidateEvidence(now time.Time) (*verifiedEgressEvidence, error) {
	if !e.fresh(now) || !validRouteProbeInfo(&e.info, &e.intent) ||
		!helperauth.ValidHelperID(e.helperID) || e.nonce != e.info.AttemptNonce {
		return nil, errEvidenceUnavailable
	}
	return &verifiedEgressEvidence{
		intent: e.intent, helperID: e.helperID, nonce: e.nonce,
		ipv4: e.info.Exit.IPv4, observedAt: e.info.ObservedAt,
		recordedAt: e.recordedAt, expiresAt: e.expiresAt,
	}, nil
}
