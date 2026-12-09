package helperauth

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"reflect"
	"testing"
	"time"
)

func provisioningCheckIntent() Intent {
	return Intent{Operation: OpProvisioningCheck}
}

func TestProvisioningCheckIntentBindsNothing(t *testing.T) {
	now := time.Unix(1795500000, 0)

	if _, err := NewClaims(provisioningCheckIntent(), testHelper, now); err != nil {
		t.Fatalf("provisioning check rejected: %v", err)
	}

	fields := reflect.TypeOf(Intent{})
	for i := 0; i < fields.NumField(); i++ {
		name := fields.Field(i).Name
		if name == "Operation" {
			continue
		}

		t.Run(name, func(t *testing.T) {
			in := provisioningCheckIntent()
			field := reflect.ValueOf(&in).Elem().Field(i)

			switch field.Kind() {
			case reflect.String:
				field.SetString("x")
			case reflect.Uint16:
				field.SetUint(1)
			default:
				t.Fatalf("unhandled intent field kind %s", field.Kind())
			}

			_, err := NewClaims(in, testHelper, now)
			requireInvalid(t, err, name)
		})
	}
}

func TestProvisioningCheckCapability(t *testing.T) {
	now := time.Unix(1795500000, 0)
	token, v, private := testToken(t, provisioningCheckIntent(), now)

	requireInvalid(t, v.VerifyAndConsume(token, createLabIntent()), "used for CreateLab")

	signature, err := base64.RawURLEncoding.DecodeString(token.Signature)
	if err != nil {
		t.Fatal(err)
	}
	signature[0] ^= 1
	forged := token
	forged.Signature = base64.RawURLEncoding.EncodeToString(signature)
	requireInvalid(t, v.VerifyAndConsume(forged, provisioningCheckIntent()), "bad signature")

	if err := v.VerifyAndConsume(token, provisioningCheckIntent()); err != nil {
		t.Fatal(err)
	}

	if err := v.VerifyAndConsume(token, provisioningCheckIntent()); !errors.Is(err, ErrCapabilityReplay) {
		t.Fatalf("replay: got %v", err)
	}

	lab, _, _ := testToken(t, createLabIntent(), now)
	requireInvalid(t, v.VerifyAndConsume(lab, provisioningCheckIntent()), "CreateLab token as a check")

	expired, err := Mint(private, Claims{Version: Version, Intent: provisioningCheckIntent(), HelperID: testHelper,
		Nonce: "ffeeddccbbaa99887766554433221100", IssuedAt: now.Unix() - 60, NotAfter: now.Unix() - 30})
	if err != nil {
		t.Fatal(err)
	}
	requireInvalid(t, v.VerifyAndConsume(expired, provisioningCheckIntent()), "expired")

	earlier, err := Mint(private, Claims{Version: Version, Intent: provisioningCheckIntent(),
		HelperID: "helper_ffffffffffffffffffffffffffffffff", Nonce: "aabbccddeeff00112233445566778899",
		IssuedAt: now.Unix(), NotAfter: now.Unix() + 30})
	if err != nil {
		t.Fatal(err)
	}
	requireInvalid(t, v.VerifyAndConsume(earlier, provisioningCheckIntent()), "another helper epoch")
}

// The controller's TestLabSignerGolden pins the same vector.
func TestProvisioningCheckSigningMessageGolden(t *testing.T) {
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x42}, ed25519.SeedSize))

	claims := Claims{Version: Version, Intent: provisioningCheckIntent(), HelperID: testHelper,
		Nonce: "00112233445566778899aabbccddeeff", IssuedAt: 1795500000, NotAfter: 1795500030}

	wantMessage := "egresslab/helper-capability/v1\x00" +
		`{"version":1,"intent":{"operation":"ProvisioningCheckV1","profile_id":"","namespace":""},` +
		`"helper_id":"helper_0123456789abcdef0123456789abcdef","nonce":"00112233445566778899aabbccddeeff",` +
		`"issued_at":1795500000,"not_after":1795500030}`

	msg, err := signingMessage(claims)
	if err != nil {
		t.Fatal(err)
	}

	if string(msg) != wantMessage {
		t.Fatalf("signing message changed:\n got %q\nwant %q", msg, wantMessage)
	}

	token, err := Mint(private, claims)
	if err != nil {
		t.Fatal(err)
	}

	const wantSignature = "_Vt3p-U8yZobilgeMd9d4bLGIvQkDLv2RETsv2mpC__0cPUSwlK77oW7_2J7ZcT-47LYNcd1k0mMBjW6c28DDw"
	if token.Signature != wantSignature {
		t.Fatalf("signature changed: %s", token.Signature)
	}
}
