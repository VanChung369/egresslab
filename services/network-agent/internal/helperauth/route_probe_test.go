package helperauth

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"testing"
	"time"
)

func TestRouteProbeCapability(t *testing.T) {
	now := time.Unix(1795500000, 0)
	intent, err := NewRouteProbeIntent(testProfile, testLab, "9.9.9.9", testGenerationA)
	if err != nil {
		t.Fatal(err)
	}
	token, verifier, private := testToken(t, intent, now)
	legacy := intent
	legacy.Operation = OpPermitMultiProbeV2
	requireInvalid(t, verifier.VerifyAndConsume(token, legacy), "route capability used as V2")
	legacyClaims := token.Claims
	legacyClaims.Intent = legacy
	legacyToken, err := Mint(private, legacyClaims)
	if err != nil {
		t.Fatal(err)
	}
	requireInvalid(t, verifier.VerifyAndConsume(legacyToken, intent), "V2 capability used as route probe")

	foreign := intent
	foreign.TunnelGeneration = testGenerationB
	requireInvalid(t, verifier.VerifyAndConsume(token, foreign), "foreign generation")
	tampered := token
	tampered.Claims.Intent = foreign
	requireInvalid(t, verifier.VerifyAndConsume(tampered, foreign), "tampered generation")
	otherEpoch, err := NewVerifierWithClock(private.Public().(ed25519.PublicKey),
		"helper_ffffffffffffffffffffffffffffffff", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	requireInvalid(t, otherEpoch.VerifyAndConsume(token, intent), "another helper epoch")

	if err := verifier.VerifyAndConsume(token, intent); err != nil {
		t.Fatal(err)
	}
	if err := verifier.VerifyAndConsume(token, intent); !errors.Is(err, ErrCapabilityReplay) {
		t.Fatalf("route capability replay: %v", err)
	}
}

func TestRouteProbeIntentPolicy(t *testing.T) {
	intent, err := NewRouteProbeIntent(testProfile, testLab, "9.9.9.9", testGenerationA)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Intent){
		"invalid profile":     func(i *Intent) { i.ProfileID = "invalid" },
		"hop namespace":       func(i *Intent) { i.Namespace = "egresslab-hop-0123456789abcdef" },
		"missing generation":  func(i *Intent) { i.TunnelGeneration = "" },
		"private probe pin":   func(i *Intent) { i.ProbeIPv4 = "10.0.0.1" },
		"stage ID":            func(i *Intent) { i.StageID = testStage },
		"entry stage":         func(i *Intent) { i.EntryStageID = testStage },
		"evidence nonce":      func(i *Intent) { i.EvidenceNonce = "00112233445566778899aabbccddeeff" },
		"reservation nonce":   func(i *Intent) { i.ReservationNonce = "00112233445566778899aabbccddeeff" },
		"egress address":      func(i *Intent) { i.EgressIPv4 = "8.8.8.8" },
		"destination address": func(i *Intent) { i.DestinationIPv4 = "8.8.4.4" },
		"destination port":    func(i *Intent) { i.DestinationPort = 443 },
		"stage role":          func(i *Intent) { i.StageRole = StageRoleEntry },
		"recovery epoch":      func(i *Intent) { i.OriginalHelperID = testHelper },
	} {
		t.Run(name, func(t *testing.T) {
			bad := intent
			mutate(&bad)
			if err := validateIntent(bad); !errors.Is(err, ErrInvalidCapability) {
				t.Fatalf("invalid intent accepted: %v", err)
			}
		})
	}
}

// The signature was cross-checked with OpenSSL Ed25519 using the same seed and message.
func TestRouteProbeSigningMessageGolden(t *testing.T) {
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x42}, ed25519.SeedSize))
	intent, err := NewRouteProbeIntent(testProfile, testLab, "9.9.9.9", testGenerationA)
	if err != nil {
		t.Fatal(err)
	}
	claims := Claims{Version: Version, Intent: intent, HelperID: testHelper, Nonce: "00112233445566778899aabbccddeeff",
		IssuedAt: 1795500000, NotAfter: 1795500030}
	wantMessage := "egresslab/helper-capability/v1\x00" +
		`{"version":1,"intent":{"operation":"PermitRouteProbeV1","profile_id":"profile_0123456789abcdef",` +
		`"namespace":"egresslab-lab-0123456789abcdef","probe_ipv4":"9.9.9.9",` +
		`"tunnel_generation":"tunnelgen_0123456789abcdef0123456789abcdef"},` +
		`"helper_id":"helper_0123456789abcdef0123456789abcdef","nonce":"00112233445566778899aabbccddeeff",` +
		`"issued_at":1795500000,"not_after":1795500030}`
	msg, err := signingMessage(claims)
	if err != nil || string(msg) != wantMessage {
		t.Fatalf("unexpected signing message: %q (%v)", msg, err)
	}
	const wantSignature = "88lvbwVVIVg3f5E-wYMtW84l4qBxCFi8DsPUmdqkQPq5rwIMDVxy4FVktxjjyyn4RL9ySvNiiYfxYNUAd2ABBQ"
	token, err := Mint(private, claims)
	if err != nil || token.Signature != wantSignature {
		t.Fatalf("unexpected signature: %s (%v)", token.Signature, err)
	}
}
