//go:build linux

package helperipc

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/netip"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func provisioningSigner(t *testing.T) (*helperauth.Verifier, func(helperauth.Intent) helperauth.SignedCapability) {
	t.Helper()

	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	id, err := helperauth.NewHelperID()
	if err != nil {
		t.Fatal(err)
	}

	mint := func(intent helperauth.Intent) helperauth.SignedCapability {
		t.Helper()

		claims, err := helperauth.NewClaims(intent, id, time.Now())
		if err != nil {
			t.Fatal(err)
		}

		token, err := helperauth.Mint(private, claims)
		if err != nil {
			t.Fatal(err)
		}

		return token
	}

	return testVerifier(t, public, id), mint
}

func TestProvisioningCheckIsOnlyAnAuthorizeCheck(t *testing.T) {
	v, mint := provisioningSigner(t)
	backend := &fakeLifecycleBackend{}
	labs := NewLabLifecycle(backend)
	socket := serveLifecycleTest(t, v, labs)

	check := helperauth.Intent{Operation: helperauth.OpProvisioningCheck}
	create := helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: lifecycleProfile}
	token := mint(check)

	for name, req := range map[string]Request{
		"CreateLab intent":       {Version: Version, Operation: helperauth.OpCreateLab, Intent: &create, Capability: &token},
		"check intent as create": {Version: Version, Operation: helperauth.OpCreateLab, Intent: &check, Capability: &token},
		"check as an operation":  {Version: Version, Operation: helperauth.OpProvisioningCheck, Intent: &check, Capability: &token},
	} {
		if resp := rawRequest(t, socket, req); resp.OK || resp.NetworkReady || resp.Lab != nil {
			t.Fatalf("%s: %+v", name, resp)
		}
	}

	checked, err := CheckCapability(context.Background(), socket, check, token)
	if err != nil || !checked.OK || checked.NetworkReady || checked.Operation != OpAuthorizeCheck ||
		checked.Lab != nil || checked.Labs != nil || checked.Info != nil {
		t.Fatalf("provisioning check: %+v %v", checked, err)
	}

	if _, err := CheckCapability(context.Background(), socket, check, token); err == nil ||
		err.Error() != "authorization denied" {
		t.Fatalf("replay: %v", err)
	}

	labs.mu.Lock()
	defer labs.mu.Unlock()

	if backend.created != 0 || labs.labs.count() != 0 {
		t.Fatal("a provisioning check created a lab")
	}
}

func TestProvisioningCheckCannotOpenAProxyStream(t *testing.T) {
	v, mint := provisioningSigner(t)
	check := helperauth.Intent{Operation: helperauth.OpProvisioningCheck}
	token := mint(check)

	stream, err := helperauth.NewOpenProxyStreamIntent(helperauth.Intent{
		Operation: helperauth.OpPrepareEgressLease, ProfileID: lifecycleProfile,
		Namespace: "egresslab-lab-0123456789abcdef", ProbeIPv4: "9.9.9.9",
		TunnelGeneration: "tunnelgen_0123456789abcdef0123456789abcdef",
		EvidenceNonce:    "ffeeddccbbaa99887766554433221100",
		ReservationNonce: "aabbccddeeff00112233445566778899",
		RuntimeID:        "runtime_0123456789abcdef0123456789abcdef",
		AuthorityID:      "authority_0123456789abcdef0123456789abcdef",
		ReservationID:    "reservation_0123456789abcdef0123456789abcdef",
		EgressIPv4:       "8.8.4.4",
	}, netip.MustParseAddrPort("93.184.216.34:443"))
	if err != nil {
		t.Fatal(err)
	}

	for name, req := range map[string]Request{
		"stream intent":          {Version: Version, Operation: helperauth.OpOpenProxyStream, Intent: &stream, Capability: &token},
		"check intent as stream": {Version: Version, Operation: helperauth.OpOpenProxyStream, Intent: &check, Capability: &token},
	} {
		if err := consumeProxyRequest(req, v); err == nil {
			t.Fatalf("%s: a provisioning check opened a stream", name)
		}
	}

	if err := v.VerifyAndConsume(token, check); err != nil {
		t.Fatalf("refused streams consumed the check: %v", err)
	}
}
