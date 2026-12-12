package helperauth

import (
	"bytes"
	"crypto/ed25519"
	"strings"
	"testing"
)

// The double-hop operations' signing messages and signatures, also in the controller's
// TestLabSignerGolden, so both sign the route fields alike. Cross-checked with OpenSSL 3
// (openssl pkeyutl -sign -rawin) using the same seed.
func TestRouteSigningMessageGolden(t *testing.T) {
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x42}, ed25519.SeedSize))
	for _, tc := range []struct {
		intent    Intent
		json      string
		signature string
	}{
		{Intent{Operation: OpConnectRoute, ProfileID: "profile_0123456789abcdef", Namespace: "egresslab-lab-0123456789abcdef",
			EntryStageID: "wgstage_0123456789abcdef0123456789abcdef", ExitStageID: "wgstage_fedcba9876543210fedcba9876543210"},
			`{"operation":"ConnectRouteV1","profile_id":"profile_0123456789abcdef","namespace":"egresslab-lab-0123456789abcdef",` +
				`"entry_stage_id":"wgstage_0123456789abcdef0123456789abcdef","exit_stage_id":"wgstage_fedcba9876543210fedcba9876543210"}`,
			"0rEdbP83kgLziY9gk8ab6OhggD05fMGirPcs2QwRu4NDfSk2qtcUE6ourwDMqVl3iL-mbFSiQX4jTaeMo3kMBQ"},
		{Intent{Operation: OpStageRouteWireGuard, ProfileID: "profile_0123456789abcdef", ConfigSHA256: strings.Repeat("ab", 32),
			StageRole: StageRoleExit},
			`{"operation":"StageRouteWireGuardConfigV1","profile_id":"profile_0123456789abcdef","namespace":"",` +
				`"config_sha256":"` + strings.Repeat("ab", 32) + `","stage_role":"exit"}`,
			"i2OvW_uEQplHygitjv6mCrDU5N-ziPPQ7ktbu8MCPtADYk8yD6TjZf2hHrvEMaDIvAwt7ppK-mDpYN7j2uyRCA"},
		{Intent{Operation: OpReserveRouteEgressCandidate, ProfileID: "profile_0123456789abcdef",
			Namespace: "egresslab-lab-0123456789abcdef", ProbeIPv4: "9.9.9.9",
			TunnelGeneration: "tunnelgen_0123456789abcdef0123456789abcdef", EvidenceNonce: "ffeeddccbbaa99887766554433221100"},
			`{"operation":"ReserveRouteEgressCandidateV1","profile_id":"profile_0123456789abcdef",` +
				`"namespace":"egresslab-lab-0123456789abcdef","probe_ipv4":"9.9.9.9",` +
				`"tunnel_generation":"tunnelgen_0123456789abcdef0123456789abcdef","evidence_nonce":"ffeeddccbbaa99887766554433221100"}`,
			"C1OlyI3QMvTCdmnL4A_QvaoEvjuhHX6qMF3UWlzvJoHsOojVfGTbdcyhF0sJieOKyVKxlZZjEvnRqRWcjvq1DA"},
	} {
		claims := Claims{Version: Version, Intent: tc.intent, HelperID: testHelper, Nonce: "00112233445566778899aabbccddeeff",
			IssuedAt: 1795500000, NotAfter: 1795500030}
		want := "egresslab/helper-capability/v1\x00" + `{"version":1,"intent":` + tc.json +
			`,"helper_id":"helper_0123456789abcdef0123456789abcdef","nonce":"00112233445566778899aabbccddeeff",` +
			`"issued_at":1795500000,"not_after":1795500030}`
		msg, err := signingMessage(claims)
		if err != nil || string(msg) != want {
			t.Fatalf("%s signing message changed: %v\n got %q\nwant %q", tc.intent.Operation, err, msg, want)
		}
		token, err := Mint(private, claims)
		if err != nil || token.Signature != tc.signature {
			t.Fatalf("%s signature changed: %v %s", tc.intent.Operation, err, token.Signature)
		}
	}
}
