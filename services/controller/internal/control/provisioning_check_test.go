package control

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"
)

func TestMintProvisioningCheck(t *testing.T) {
	signer, _, info := labTestFixture()
	now := time.Unix(1795500000, 0)

	capability, err := MintProvisioningCheck(signer, info, now)
	if err != nil {
		t.Fatal(err)
	}

	if capability.Claims.Intent != (LabIntent{Operation: LabProvisioningCheckOp}) ||
		capability.Claims.HelperID != info.HelperID ||
		capability.Claims.IssuedAt != now.Unix() ||
		capability.Claims.NotAfter-capability.Claims.IssuedAt != 30 {
		t.Fatalf("invalid signed claims: %+v", capability.Claims)
	}

	raw, err := json.Marshal(capability.Claims)
	if err != nil {
		t.Fatal(err)
	}

	signature, err := base64.RawURLEncoding.DecodeString(capability.Signature)
	if err != nil {
		t.Fatal(err)
	}

	public, _ := signer.PublicKey()
	if !ed25519.Verify(public, append([]byte(labCapabilityDomain), raw...), signature) {
		t.Fatal("invalid signature")
	}

	again, err := MintProvisioningCheck(signer, info, now)
	if err != nil || again.Claims.Nonce == capability.Claims.Nonce {
		t.Fatalf("nonce reused: %v", err)
	}
}

func TestMintProvisioningCheckRefusesWithoutSigning(t *testing.T) {
	_, _, info := labTestFixture()

	wrongKey := info
	wrongKey.PublicKeySHA256 = "0000000000000000000000000000000000000000000000000000000000000000"

	for name, tt := range map[string]struct {
		info LabHelperInfo
		now  time.Time
	}{
		"untrusted helper key": {wrongKey, time.Unix(1795500000, 0)},
		"unconfigured helper":  {LabHelperInfo{}, time.Unix(1795500000, 0)},
		"clock at epoch":       {info, time.Unix(0, 0)},
	} {
		signer := newSeedSigner()

		if _, err := MintProvisioningCheck(signer, tt.info, tt.now); err == nil {
			t.Errorf("%s: capability minted", name)
		}

		if signer.signs != 0 {
			t.Errorf("%s: signer was called", name)
		}
	}
}
