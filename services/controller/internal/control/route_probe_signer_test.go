package control

import (
	"testing"
	"time"
)

func TestMintPermitRouteProbe(t *testing.T) {
	f := newRouteProbeTargetFixture()
	signer := newSeedSigner()
	now := time.Unix(1795500000, 0)
	mint := func(f routeProbeTargetFixture) (LabCapability, error) {
		return mintPermitRouteProbe(signer, f.profile, f.binding, f.helper, f.lab, f.target, now)
	}
	if _, err := mint(f); err == nil || signer.signs != 0 {
		t.Fatalf("interface 3 reached signing: %v", err)
	}
	f.helper.Interface = LabRouteProbeInterface
	if _, err := mint(f); err == nil || signer.signs != 0 {
		t.Fatalf("legacy target metadata reached signing: %v", err)
	}
	f.target.Policy = LabRouteProbeOp
	capability, err := mint(f)
	if err != nil {
		t.Fatal(err)
	}
	claims := capability.Claims
	expected := LabIntent{Operation: LabRouteProbeOp, ProfileID: f.profile.ID, Namespace: f.binding.Namespace,
		ProbeIPv4: f.target.IdentIPv4, TunnelGeneration: testLabGenerationA}
	if claims.Intent != expected || claims.HelperID != f.helper.HelperID || !labProbeNoncePattern.MatchString(claims.Nonce) ||
		claims.NotAfter-claims.IssuedAt != 30 || signer.signs != 1 {
		t.Fatalf("incorrect route capability: %+v", claims)
	}

	for name, mutate := range map[string]func(*routeProbeTargetFixture){
		"single hop": func(f *routeProbeTargetFixture) {
			f.profile.Route = RouteDefinition{}
			f.lab.Topology, f.target.Topology = "", ""
		},
		"stale epoch": func(f *routeProbeTargetFixture) {
			f.target.HelperID = "helper_ffffffffffffffffffffffffffffffff"
		},
		"invalid generation": func(f *routeProbeTargetFixture) { f.target.TunnelGeneration = "invalid" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := f
			mutate(&bad)
			if _, err := mint(bad); err == nil || signer.signs != 1 {
				t.Fatalf("invalid route target reached signing: %v", err)
			}
		})
	}
}
