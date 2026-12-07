package helperipc

import (
	"crypto/ed25519"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func routeProbeEvidenceFixture(t *testing.T) (RouteProbeInfo, helperauth.SignedCapability, time.Time) {
	t.Helper()
	accepted := time.Unix(1795500000, 0).UTC()
	intent, err := helperauth.NewRouteProbeIntent("profile_0123456789abcdef", "egresslab-lab-0123456789abcdef", "9.9.9.9", ipcGenerationA)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := helperauth.NewClaims(intent, "helper_0123456789abcdef0123456789abcdef", accepted)
	if err != nil {
		t.Fatal(err)
	}
	token, err := helperauth.Mint(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)), claims)
	if err != nil {
		t.Fatal(err)
	}
	hop := func(start time.Time, ip string) MultiProbeObservation {
		address := netip.MustParseAddr(ip)
		observedAt := start.Add(time.Second)
		return MultiProbeObservation{
			TunnelGeneration: intent.TunnelGeneration, IPv4: address,
			StartedAt: start, FinishedAt: start.Add(4 * time.Second), ObservedAt: observedAt,
			HandshakeAt: start.Add(-time.Second),
			Sources: []MultiProbeSourceObservation{
				{Source: helperauth.MultiProbeCloudflareSource, DestinationIPv4: netip.MustParseAddr(helperauth.MultiProbeCloudflareIPv4),
					IPv4: address, ObservedAt: observedAt},
				{Source: helperauth.MultiProbeIdentSource, DestinationIPv4: netip.MustParseAddr(intent.ProbeIPv4),
					IPv4: address, ObservedAt: observedAt.Add(time.Second)},
			},
		}
	}
	entry := hop(accepted, "8.8.8.8")
	return RouteProbeInfo{
		ProfileID: intent.ProfileID, Namespace: intent.Namespace, Topology: LabDoubleHop,
		TunnelGeneration: intent.TunnelGeneration, AttemptNonce: claims.Nonce,
		Entry: entry, Exit: hop(accepted.Add(5*time.Second), "8.8.4.4"), ObservedAt: entry.ObservedAt,
	}, token, accepted
}

func TestRouteCandidateRetainsProbeDeadline(t *testing.T) {
	info, token, accepted := routeProbeEvidenceFixture(t)
	now := info.Exit.FinishedAt.Add(time.Second)
	record, err := newVerifiedRouteEvidence(info, token, accepted, now)
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := record.candidateEvidence(now)
	if err != nil || candidate.ipv4 != info.Exit.IPv4 || !candidate.observedAt.Equal(info.Entry.ObservedAt) ||
		!candidate.expiresAt.Equal(accepted.Add(verifiedProbeEvidenceTTL)) || candidate.intent.Operation != helperauth.OpPermitRouteProbe {
		t.Fatalf("route candidate did not retain its evidence identity and deadline: %+v %v", candidate, err)
	}
	if _, err := record.candidateEvidence(candidate.expiresAt); !errors.Is(err, errEvidenceUnavailable) {
		t.Fatalf("expired evidence became a candidate: %v", err)
	}
}

func TestRouteProbeEvidenceBinding(t *testing.T) {
	info, token, _ := routeProbeEvidenceFixture(t)
	if !validRouteProbeForCapability(&info, &token.Claims.Intent, &token) {
		t.Fatal("valid route evidence refused")
	}
	if validRouteProbeForCapability(nil, &token.Claims.Intent, &token) ||
		validRouteProbeForCapability(&info, nil, &token) || validRouteProbeForCapability(&info, &token.Claims.Intent, nil) {
		t.Fatal("missing evidence, intent or capability accepted")
	}
	for name, mutate := range map[string]func(*RouteProbeInfo, *helperauth.SignedCapability){
		"legacy operation": func(_ *RouteProbeInfo, c *helperauth.SignedCapability) {
			c.Claims.Intent.Operation = helperauth.OpPermitMultiProbeV2
		},
		"capability version": func(_ *RouteProbeInfo, c *helperauth.SignedCapability) { c.Claims.Version++ },
		"malformed helper":   func(_ *RouteProbeInfo, c *helperauth.SignedCapability) { c.Claims.HelperID = "invalid" },
		"long capability TTL": func(_ *RouteProbeInfo, c *helperauth.SignedCapability) {
			c.Claims.NotAfter++
		},
		"wrong topology": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) { i.Topology = "" },
		"wrong profile":  func(i *RouteProbeInfo, _ *helperauth.SignedCapability) { i.ProfileID = "profile_ffffffffffffffff" },
		"wrong namespace": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) {
			i.Namespace = "egresslab-lab-ffffffffffffffff"
		},
		"wrong generation":       func(i *RouteProbeInfo, _ *helperauth.SignedCapability) { i.TunnelGeneration = ipcGenerationB },
		"wrong entry generation": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) { i.Entry.TunnelGeneration = ipcGenerationB },
		"wrong exit generation":  func(i *RouteProbeInfo, _ *helperauth.SignedCapability) { i.Exit.TunnelGeneration = ipcGenerationB },
		"wrong nonce": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) {
			i.AttemptNonce = "ffffffffffffffffffffffffffffffff"
		},
		"missing entry source": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) { i.Entry.Sources = i.Entry.Sources[:1] },
		"missing exit source":  func(i *RouteProbeInfo, _ *helperauth.SignedCapability) { i.Exit.Sources = i.Exit.Sources[:1] },
		"same egress": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) {
			i.Exit.IPv4 = i.Entry.IPv4
			for j := range i.Exit.Sources {
				i.Exit.Sources[j].IPv4 = i.Entry.IPv4
			}
		},
		"entry disagreement": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) { i.Entry.Sources[1].IPv4 = i.Exit.IPv4 },
		"exit source pin": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) {
			i.Exit.Sources[1].DestinationIPv4 = i.Entry.IPv4
		},
		"exit source time": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) {
			i.Exit.Sources[1].ObservedAt = i.Exit.FinishedAt.Add(time.Nanosecond)
		},
		"exit starts while entry is running": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) {
			i.Exit.StartedAt = i.Entry.FinishedAt.Add(-time.Nanosecond)
		},
		"combined interval too long": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) {
			i.Exit.FinishedAt = i.Entry.StartedAt.Add(lifecycleTimeout + time.Nanosecond)
		},
		"freshness based on exit": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) { i.ObservedAt = i.Exit.ObservedAt },
		"stale entry handshake": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) {
			i.Entry.HandshakeAt = i.Entry.FinishedAt.Add(-maxProbeHandshakeAge - time.Second)
		},
		"future exit handshake": func(i *RouteProbeInfo, _ *helperauth.SignedCapability) {
			i.Exit.HandshakeAt = i.Exit.FinishedAt.Add(time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			info, token, _ := routeProbeEvidenceFixture(t)
			mutate(&info, &token)
			if validRouteProbeForCapability(&info, &token.Claims.Intent, &token) {
				t.Fatal("invalid route evidence accepted")
			}
		})
	}
}

func TestRouteProbeEvidenceFreshnessAndOwnership(t *testing.T) {
	info, token, accepted := routeProbeEvidenceFixture(t)
	// The capability expires before the response in this fixture. It was valid at acceptance.
	now := accepted.Add(40 * time.Second)
	evidence, err := newVerifiedRouteEvidence(info, token, accepted, now)
	expires := accepted.Add(verifiedProbeEvidenceTTL)
	if err != nil || evidence.intent != token.Claims.Intent || evidence.helperID != token.Claims.HelperID ||
		evidence.nonce != token.Claims.Nonce || !evidence.expiresAt.Equal(expires) ||
		!evidence.fresh(expires.Add(-time.Nanosecond)) || evidence.fresh(expires) || evidence.fresh(now.Add(-time.Second)) {
		t.Fatalf("wrong evidence freshness or binding: %+v, %v", evidence, err)
	}
	entrySource, exitSource := info.Entry.Sources[0], info.Exit.Sources[1]
	info.Entry.Sources[0] = MultiProbeSourceObservation{}
	info.Exit.Sources[1] = MultiProbeSourceObservation{}
	if evidence.info.Entry.Sources[0] != entrySource || evidence.info.Exit.Sources[1] != exitSource {
		t.Fatal("verified evidence borrowed mutable source slices")
	}

	info, token, accepted = routeProbeEvidenceFixture(t)
	if _, err := newVerifiedRouteEvidence(info, token, accepted, accepted.Add(verifiedProbeEvidenceTTL)); !errors.Is(err, errVerifiedEvidenceExpired) {
		t.Fatalf("acceptance deadline did not expire evidence: %v", err)
	}
	// Recorded source time can be just before acceptance within tolerance. Its deadline wins.
	info.Entry.StartedAt = accepted.Add(-time.Second)
	info.Entry.ObservedAt = accepted.Add(-500 * time.Millisecond)
	info.Entry.Sources[0].ObservedAt = info.Entry.ObservedAt
	info.ObservedAt = info.Entry.ObservedAt
	expires = info.ObservedAt.Add(verifiedProbeEvidenceTTL)
	evidence, err = newVerifiedRouteEvidence(info, token, accepted, now)
	if err != nil || !evidence.expiresAt.Equal(expires) || evidence.fresh(expires) {
		t.Fatalf("oldest source did not set expiry: %+v, %v", evidence, err)
	}
	if _, err := newVerifiedRouteEvidence(info, token, accepted, expires); !errors.Is(err, errVerifiedEvidenceExpired) {
		t.Fatalf("oldest source deadline did not expire evidence: %v", err)
	}
}

func TestRouteProbeEvidenceAttemptTiming(t *testing.T) {
	for _, tt := range []struct {
		name          string
		accepted, now time.Duration
	}{
		{name: "clock went backward", accepted: time.Second, now: 0},
		{name: "entry started before acceptance", accepted: 2 * time.Second, now: 10 * time.Second},
		{name: "exit finished in the future", accepted: 0, now: 8 * time.Second},
		{name: "capability expired before acceptance", accepted: helperauth.MaxTTL, now: helperauth.MaxTTL + time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			info, token, base := routeProbeEvidenceFixture(t)
			if _, err := newVerifiedRouteEvidence(info, token, base.Add(tt.accepted), base.Add(tt.now)); !errors.Is(err, errLabUncertain) {
				t.Fatalf("invalid attempt accepted: %v", err)
			}
		})
	}
}
