package helperipc

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const testStageID = "wgstage_0123456789abcdef0123456789abcdef"

func stageSigner(t *testing.T) (*helperauth.Verifier, func(helperauth.Intent) *helperauth.SignedCapability) {
	t.Helper()

	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	id, err := helperauth.NewHelperID()
	if err != nil {
		t.Fatal(err)
	}

	mint := func(intent helperauth.Intent) *helperauth.SignedCapability {
		t.Helper()

		claims, err := helperauth.NewClaims(intent, id, time.Now())
		if err != nil {
			t.Fatal(err)
		}

		token, err := helperauth.Mint(private, claims)
		if err != nil {
			t.Fatal(err)
		}

		return &token
	}

	return testVerifier(t, public, id), mint
}

func stageRequest(profileID string, config []byte, mint func(helperauth.Intent) *helperauth.SignedCapability) Request {
	intent := helperauth.Intent{
		Operation:    helperauth.OpStageWireGuardConfig,
		ProfileID:    profileID,
		ConfigSHA256: ConfigSHA256(config),
	}

	return Request{Version: Version, Operation: intent.Operation, Intent: &intent, Capability: mint(intent), Config: config}
}

type fakeStager struct {
	calls  int
	config []byte
	err    error
}

func (f *fakeStager) stage(profileID string, config []byte) (StageInfo, error) {
	f.calls++
	f.config = bytes.Clone(config)

	if f.err != nil {
		return StageInfo{}, f.err
	}

	return StageInfo{ProfileID: profileID, StageID: testStageID, Compatible: true}, nil
}

func TestStageConfigLifecycle(t *testing.T) {
	v, mint := stageSigner(t)
	labs := NewLabLifecycle(&fakeLifecycleBackend{})
	stager := &fakeStager{}
	config := []byte("[Interface]\nPrivateKey = test\n")

	req := stageRequest(lifecycleProfile, config, mint)

	info, err := labs.stageConfig(req, v, stager.stage)
	if err != nil || info.StageID != testStageID || !bytes.Equal(stager.config, config) {
		t.Fatalf("stage: %+v %v", info, err)
	}

	if _, err := labs.stageConfig(req, v, stager.stage); labCode(err) != CodeAuthorizationDenied || stager.calls != 1 {
		t.Fatalf("replayed capability: %v", err)
	}

	tampered := stageRequest(lifecycleProfile, config, mint)
	tampered.Config = []byte("[Interface]\nPrivateKey = other\n")

	otherDigest := stageRequest(lifecycleProfile, config, mint)
	signed := *otherDigest.Intent
	signed.ConfigSHA256 = ConfigSHA256([]byte("other"))
	otherDigest.Capability = mint(signed)

	unsigned := stageRequest(lifecycleProfile, config, mint)
	unsigned.Capability = nil

	empty := stageRequest(lifecycleProfile, nil, mint)
	large := stageRequest(lifecycleProfile, bytes.Repeat([]byte{'a'}, MaxStagedConfigBytes+1), mint)

	for name, tc := range map[string]struct {
		req  Request
		code string
	}{
		"config not the signed one":  {tampered, CodeInvalidRequest},
		"capability for other bytes": {otherDigest, CodeAuthorizationDenied},
		"no capability":              {unsigned, CodeAuthorizationDenied},
		"empty config":               {empty, CodeInvalidRequest},
		"config over 16 KiB":         {large, CodeInvalidRequest},
	} {
		if _, err := labs.stageConfig(tc.req, v, stager.stage); labCode(err) != tc.code {
			t.Errorf("%s: %v", name, err)
		}
	}

	if stager.calls != 1 {
		t.Fatalf("stager called %d times", stager.calls)
	}
}

func TestStageConfigWaitsForNoLab(t *testing.T) {
	v, mint := stageSigner(t)
	labs := NewLabLifecycle(&fakeLifecycleBackend{})
	stager := &fakeStager{}
	ctx := context.Background()

	create := helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: lifecycleProfile}

	lab, err := labs.execute(ctx, Request{Version: Version, Operation: create.Operation, Intent: &create, Capability: mint(create)}, v)
	if err != nil {
		t.Fatal(err)
	}

	req := stageRequest(lifecycleProfile, []byte("[Interface]\n"), mint)

	if _, err := labs.stageConfig(req, v, stager.stage); labCode(err) != CodeLabExists {
		t.Fatalf("staged under a lab: %v", err)
	}

	if _, err := labs.execute(ctx, existingLabRequest(OpDeleteLab, lab), v); err != nil {
		t.Fatal(err)
	}

	release, acquired := labs.tryLockProfileOperation(lifecycleProfile)
	if !acquired {
		t.Fatal("guard not taken")
	}

	if _, err := labs.stageConfig(req, v, stager.stage); labCode(err) != CodeLabBusy {
		t.Fatalf("staged beside a running operation: %v", err)
	}

	release()

	if _, err := labs.stageConfig(req, v, stager.stage); err != nil || stager.calls != 1 {
		t.Fatalf("a refused stage consumed its capability: %v", err)
	}
}

func TestStageConfigRefusals(t *testing.T) {
	v, mint := stageSigner(t)
	labs := NewLabLifecycle(&fakeLifecycleBackend{})

	for _, tc := range []struct {
		err  error
		code string
	}{
		{ErrConfigRefused, CodeConfigInvalid},
		{errors.New("vault write failed"), CodeInternal},
	} {
		stager := &fakeStager{err: tc.err}

		_, err := labs.stageConfig(stageRequest(lifecycleProfile, []byte("[Interface]\n"), mint), v, stager.stage)
		if code := labCode(err); code != tc.code || strings.Contains(labMessages[code], "Interface") {
			t.Fatalf("%v: %s", tc.err, code)
		}
	}

	if labMessages[CodeConfigInvalid] == "" || !knownCodes[CodeConfigInvalid] {
		t.Fatal("CONFIG_INVALID has no message")
	}
}

func TestStageConfigClientChecksBeforeDialing(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "missing.sock")
	ctx := context.Background()

	for name, tc := range map[string]struct {
		profile string
		config  []byte
	}{
		"profile":      {"profile_0123", []byte("[Interface]\n")},
		"empty config": {lifecycleProfile, nil},
		"large config": {lifecycleProfile, bytes.Repeat([]byte{'a'}, MaxStagedConfigBytes+1)},
	} {
		if _, err := StageWireGuardConfig(ctx, socket, tc.profile, tc.config, helperauth.SignedCapability{}); ErrorCode(err) != CodeInvalidRequest {
			t.Errorf("%s: %v", name, err)
		}
	}

	_, err := StageWireGuardConfig(ctx, socket, lifecycleProfile, []byte("[Interface]\n"), helperauth.SignedCapability{})
	if ErrorCode(err) != CodeRuntimeUnavailable {
		t.Fatalf("valid request did not dial: %v", err)
	}
}

func TestOlderHelperRefusedConfig(t *testing.T) {
	req := Request{Version: Version, Operation: helperauth.OpStageWireGuardConfig}
	old := Response{Version: Version, Code: CodeInvalidRequest, Error: "invalid request frame"}

	if !olderHelperRefusedConfig(req, old) {
		t.Fatal("an older helper's refusal not recognized")
	}

	named := old
	named.Operation = req.Operation

	other := old
	other.Error = "unexpected config"

	for name, resp := range map[string]Response{"named": named, "other refusal": other} {
		if olderHelperRefusedConfig(req, resp) {
			t.Errorf("%s taken for an older helper", name)
		}
	}

	if olderHelperRefusedConfig(Request{Version: Version, Operation: helperauth.OpCreateLab}, old) {
		t.Fatal("another operation taken for an older helper")
	}
}
