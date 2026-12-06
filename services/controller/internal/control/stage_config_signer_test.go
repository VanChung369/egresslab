package control

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestMintStageConfig(t *testing.T) {
	signer, profile, info := labTestFixture()
	now := time.Unix(1795500000, 0)
	config := []byte("[Interface]\nPrivateKey = test\n")

	token, err := MintStageConfig(signer, profile, config, info, now)
	if err != nil {
		t.Fatal(err)
	}

	want := LabIntent{Operation: LabStageConfigOp, ProfileID: profile.ID, ConfigSHA256: WireGuardConfigSHA256(config)}
	if token.Claims.Intent != want || token.Claims.NotAfter-token.Claims.IssuedAt != 30 {
		t.Fatalf("signed claims: %+v", token.Claims)
	}

	raw, err := json.Marshal(token.Claims)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Contains(raw, []byte(`"namespace":"","config_sha256":"`+want.ConfigSHA256+`"`)) || bytes.Contains(raw, []byte("PrivateKey")) {
		t.Fatalf("signed JSON: %s", raw)
	}

	signature, err := base64.RawURLEncoding.DecodeString(token.Signature)
	public, _ := signer.PublicKey()

	if err != nil || !ed25519.Verify(public, append([]byte(labCapabilityDomain), raw...), signature) {
		t.Fatal("invalid signature")
	}

	wrongKey := info
	wrongKey.PublicKeySHA256 = strings.Repeat("0", 64)

	for name, tc := range map[string]struct {
		profile RoutingProfile
		config  []byte
		info    LabHelperInfo
	}{
		"empty config":          {profile, nil, info},
		"config over 16 KiB":    {profile, bytes.Repeat([]byte{'a'}, MaxWireGuardConfigBytes+1), info},
		"untrusted helper key":  {profile, config, wrongKey},
		"no kill-switch policy": {withProfile(profile, func(p *RoutingProfile) { p.KillSwitchRequired = false }), config, info},
		"profile has a tunnel":  {withProfile(profile, func(p *RoutingProfile) { p.TunnelID = "tunnel_1" }), config, info},
		"double-hop route": {withProfile(profile, func(p *RoutingProfile) {
			p.Route = RouteDefinition{Topology: TopologyDoubleHop, Transport: TransportDirect}
		}), config, info},
	} {
		signs := signer.signs

		if _, err := MintStageConfig(signer, tc.profile, tc.config, tc.info, now); err == nil || signer.signs != signs {
			t.Errorf("%s: signed (%v)", name, err)
		}
	}

	if got := WireGuardConfigSHA256([]byte("abc")); got != hex.EncodeToString([]byte{
		0xba, 0x78, 0x16, 0xbf, 0x8f, 0x01, 0xcf, 0xea, 0x41, 0x41, 0x40, 0xde, 0x5d, 0xae, 0x22, 0x23,
		0xb0, 0x03, 0x61, 0xa3, 0x96, 0x17, 0x7a, 0x9c, 0xb4, 0x10, 0xff, 0x61, 0xf2, 0x00, 0x15, 0xad,
	}) {
		t.Fatalf("digest: %s", got)
	}
}
