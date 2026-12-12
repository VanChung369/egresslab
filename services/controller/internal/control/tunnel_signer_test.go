package control

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"
)

func TestMintConnectRoute(t *testing.T) {
	signer, profile, info := labTestFixture()
	info.RuntimeID, info.Interface = "runtime_0123456789abcdef0123456789abcdef", LabRouteInterface
	profile.Route = RouteDefinition{Topology: TopologyDoubleHop, Transport: TransportDirect}
	now := time.Unix(1795500000, 0)
	binding := RuntimeBinding{ProfileID: profile.ID, RuntimeID: info.RuntimeID, HelperEpoch: info.HelperID,
		Namespace: "egresslab-lab-0123456789abcdef"}
	entry := LabStageInfo{ProfileID: profile.ID, Compatible: true, Role: RouteStageRoleEntry,
		StageID: "wgstage_0123456789abcdef0123456789abcdef"}
	exit := LabStageInfo{ProfileID: profile.ID, Compatible: true, Role: RouteStageRoleExit,
		StageID: "wgstage_ffffffffffffffffffffffffffffffff"}
	token, err := MintConnectRoute(signer, profile, binding, info, entry, exit, now)
	if err != nil {
		t.Fatal(err)
	}
	want := LabIntent{Operation: LabConnectRouteOp, ProfileID: profile.ID, Namespace: binding.Namespace,
		EntryStageID: entry.StageID, ExitStageID: exit.StageID}
	if token.Claims.Intent != want {
		t.Fatalf("route capability: %+v", token.Claims.Intent)
	}
	before := signer.signs
	const other = "profile_fedcba9876543210"
	for name, change := range map[string]func(*RuntimeBinding, *LabHelperInfo, *LabStageInfo, *LabStageInfo){
		"stages in the wrong order":  func(_ *RuntimeBinding, _ *LabHelperInfo, en, ex *LabStageInfo) { *en, *ex = *ex, *en },
		"one stage twice":            func(_ *RuntimeBinding, _ *LabHelperInfo, en, ex *LabStageInfo) { ex.StageID = en.StageID },
		"legacy helper":              func(_ *RuntimeBinding, i *LabHelperInfo, _, _ *LabStageInfo) { i.Interface-- },
		"binding of another profile": func(b *RuntimeBinding, _ *LabHelperInfo, _, _ *LabStageInfo) { b.ProfileID = other },
		"binding of another runtime": func(b *RuntimeBinding, _ *LabHelperInfo, _, _ *LabStageInfo) {
			b.RuntimeID = "runtime_ffffffffffffffffffffffffffffffff"
		},
		"binding of another helper epoch": func(b *RuntimeBinding, _ *LabHelperInfo, _, _ *LabStageInfo) {
			b.HelperEpoch = "helper_ffffffffffffffffffffffffffffffff"
		},
		"entry of another profile": func(_ *RuntimeBinding, _ *LabHelperInfo, en, _ *LabStageInfo) { en.ProfileID = other },
		"exit of another profile":  func(_ *RuntimeBinding, _ *LabHelperInfo, _, ex *LabStageInfo) { ex.ProfileID = other },
		"incompatible exit":        func(_ *RuntimeBinding, _ *LabHelperInfo, _, ex *LabStageInfo) { ex.Compatible = false },
	} {
		b, i, en, ex := binding, info, entry, exit
		change(&b, &i, &en, &ex)
		if _, err := MintConnectRoute(signer, profile, b, i, en, ex, now); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
	if signer.signs != before {
		t.Fatal("signer called for a refused request")
	}
}

// A route stage's capability binds the config's digest and the hop it is staged for.
func TestMintRouteStageConfig(t *testing.T) {
	signer, profile, info := labTestFixture()
	info.Interface = LabRouteInterface
	profile.Route = RouteDefinition{Topology: TopologyDoubleHop, Transport: TransportDirect}
	now, config := time.Unix(1795500000, 0), []byte("[Interface]\n")
	for _, role := range []string{RouteStageRoleEntry, RouteStageRoleExit} {
		token, err := MintRouteStageConfig(signer, profile, role, config, info, now)
		want := LabIntent{Operation: LabRouteStageOp, ProfileID: profile.ID, ConfigSHA256: WireGuardConfigSHA256(config), StageRole: role}
		if err != nil || token.Claims.Intent != want {
			t.Fatalf("%s: %+v %v", role, token.Claims.Intent, err)
		}
	}
	before := signer.signs
	legacy, single := info, profile
	legacy.Interface--
	single.Route = RouteDefinition{}
	for name, err := range map[string]error{
		"another role":  mintErr(MintRouteStageConfig(signer, profile, "middle", config, info, now)),
		"no config":     mintErr(MintRouteStageConfig(signer, profile, RouteStageRoleEntry, nil, info, now)),
		"legacy helper": mintErr(MintRouteStageConfig(signer, profile, RouteStageRoleEntry, config, legacy, now)),
		"single hop":    mintErr(MintRouteStageConfig(signer, single, RouteStageRoleEntry, config, info, now)),
		"config too large": mintErr(MintRouteStageConfig(signer, profile, RouteStageRoleEntry,
			make([]byte, MaxWireGuardConfigBytes+1), info, now)),
	} {
		if err == nil {
			t.Errorf("%s: signed", name)
		}
	}
	if signer.signs != before {
		t.Fatal("signer called for a refused request")
	}
}

func mintErr(_ LabCapability, err error) error { return err }

func TestMintConnectTunnel(t *testing.T) {
	signer, profile, info := labTestFixture()
	info.RuntimeID = "runtime_0123456789abcdef0123456789abcdef"
	now := time.Unix(1795500000, 0)

	binding := RuntimeBinding{
		ProfileID:   profile.ID,
		RuntimeID:   info.RuntimeID,
		Namespace:   "egresslab-lab-0123456789abcdef",
		HelperEpoch: info.HelperID,
		UpdatedAt:   now,
	}

	stage := LabStageInfo{ProfileID: profile.ID, StageID: "wgstage_0123456789abcdef0123456789abcdef", Compatible: true}

	token, err := MintConnectTunnel(signer, profile, binding, info, stage, now)
	if err != nil {
		t.Fatal(err)
	}

	expected := LabIntent{Operation: "ConnectTunnel", ProfileID: profile.ID, Namespace: binding.Namespace, StageID: stage.StageID}

	if token.Claims.Intent != expected || token.Claims.HelperID != info.HelperID ||
		token.Claims.NotAfter-token.Claims.IssuedAt != 30 {
		t.Fatalf("invalid claims: %+v", token.Claims)
	}

	raw, err := json.Marshal(token.Claims)
	if err != nil {
		t.Fatal(err)
	}

	signature, err := base64.RawURLEncoding.DecodeString(token.Signature)
	if err != nil {
		t.Fatal(err)
	}

	public, err := signer.PublicKey()
	if err != nil {
		t.Fatal(err)
	}

	if !ed25519.Verify(public, append([]byte(labCapabilityDomain), raw...), signature) {
		t.Fatal("invalid tunnel capability signature")
	}

	type request struct {
		p RoutingProfile
		b RuntimeBinding
		i LabHelperInfo
		s LabStageInfo
	}

	tests := map[string]func(*request){
		"foreign runtime":     func(r *request) { r.b.RuntimeID = "runtime_ffffffffffffffffffffffffffffffff" },
		"no runtime ID":       func(r *request) { r.b.RuntimeID, r.i.RuntimeID = "", "" },
		"old helper epoch":    func(r *request) { r.b.HelperEpoch = "helper_ffffffffffffffffffffffffffffffff" },
		"no namespace":        func(r *request) { r.b.Namespace = "" },
		"another profile":     func(r *request) { r.b.ProfileID = "profile_ffffffffffffffff" },
		"foreign stage":       func(r *request) { r.s.ProfileID = "profile_ffffffffffffffff" },
		"malformed stage":     func(r *request) { r.s.StageID = "wgstage_x" },
		"incompatible config": func(r *request) { r.s.Compatible = false },
		"no kill switch":      func(r *request) { r.p.KillSwitchRequired = false },
		"active profile":      func(r *request) { r.p.Status = "active" },
		"double-hop route":    func(r *request) { r.p.Route = RouteDefinition{Topology: TopologyDoubleHop, Transport: TransportDirect} },
		"other helper key":    func(r *request) { r.i.PublicKeySHA256 = "00" + r.i.PublicKeySHA256[2:] },
		"no authorization":    func(r *request) { r.i.AuthorizationConfigured = false },
	}

	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			r := request{profile, binding, info, stage}
			change(&r)

			before := signer.signs

			if _, err := MintConnectTunnel(signer, r.p, r.b, r.i, r.s, now); err == nil {
				t.Fatal("unsafe capability minted")
			}

			if signer.signs != before {
				t.Fatal("signer called for a refused request")
			}
		})
	}
}
