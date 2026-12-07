package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func hopProbePolicyFixture(t *testing.T, capture string) []byte {
	t.Helper()
	return addHopPermitsToProbeCapture(t, probeCapture(t, capture), testPermits, 3)
}

func addHopPermitsToProbeCapture(t *testing.T, data []byte, policy hopPermits, packets int) []byte {
	t.Helper()

	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	listing := permitListing(policy, packets)
	permits := map[string]string{"output": listing[0], "input": listing[1]}
	objects := make([]map[string]json.RawMessage, 0, len(doc.Nftables)+len(permits))
	for _, object := range doc.Nftables {
		if raw, ok := object["rule"]; ok {
			var rule nftHopRule
			if err := json.Unmarshal(raw, &rule); err != nil {
				t.Fatal(err)
			}
			expr, err := canonicalJSON(rule.Expr)
			if err != nil {
				t.Fatal(err)
			}
			if expr == expectedProbeRules[rule.Chain] {
				var permit map[string]json.RawMessage
				if err := json.Unmarshal([]byte(permits[rule.Chain]), &permit); err != nil {
					t.Fatalf("insert exit permit in %s: %v", rule.Chain, err)
				}
				objects = append(objects, permit)
				delete(permits, rule.Chain)
			}
		}
		objects = append(objects, object)
	}
	if len(permits) != 0 {
		t.Fatal("probe permits missing from fixture")
	}
	doc.Nftables = objects
	result, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestHopProbePolicy(t *testing.T) {
	const capture = "nft-lab-probe-window.json"
	destination := netip.MustParseAddr(managedProbeIP)
	data := hopProbePolicyFixture(t, capture)
	sealed, state, err := verifyHopProbePolicy(data, testPermits, destination, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifySealedPolicy(sealed); err != nil {
		t.Fatal(err)
	}
	if state.permits != (hopPermitState{input: 41, output: 40, packets: 3}) {
		t.Fatalf("incorrect exit permit state: %+v", state.permits)
	}
	if state.probe != (probeRuleHandles{input: 17, output: 16}) {
		t.Fatalf("incorrect probe handles: %+v", state.probe)
	}

	other := netip.MustParseAddr("9.9.9.9")
	data = []byte(strings.ReplaceAll(string(data), managedProbeIP, other.String()))
	if _, _, err := verifyHopProbePolicy(data, testPermits, other, true); err != nil {
		t.Fatalf("configured alternate destination refused: %v", err)
	}
	if _, _, err := verifyHopProbePolicy(data, testPermits, destination, true); !errors.Is(err, ErrHopProbePolicy) {
		t.Fatalf("mismatched requested destination: %v", err)
	}
}

func TestHopProbePolicyRejectsDrift(t *testing.T) {
	data := string(hopProbePolicyFixture(t, "nft-lab-probe-window.json"))
	destination := netip.MustParseAddr(managedProbeIP)

	for name, mutated := range map[string]string{
		"wrong probe destination": strings.ReplaceAll(data, `"1.1.1.1"`, `"8.8.8.8"`),
		"wrong interface":         strings.ReplaceAll(data, `"wg0"`, `"eth0"`),
		"wrong probe port":        strings.ReplaceAll(data, `"right":443`, `"right":80`),
		"wrong exit endpoint":     strings.ReplaceAll(data, `"203.0.113.9"`, `"203.0.113.10"`),
		"extended timeout":        strings.Replace(data, `"timeout":30`, `"timeout":300`, 1),
		"weakened baseline":       strings.Replace(data, `"drop":null`, `"accept":null`, 1),
		"unknown JSON member":     strings.Replace(data, `"nftables":`, `"extra":null,"nftables":`, 1),
		"duplicate JSON member":   strings.Replace(data, `"nftables":`, `"NFTABLES":[],"nftables":`, 1),
		"duplicate nested member": strings.Replace(data, `"timeout":30`, `"TIMEOUT":300,"timeout":30`, 1),
		"duplicate rule handle":   strings.Replace(data, `"handle":17`, `"handle":41`, 1),
		"zero rule handle":        strings.Replace(data, `"handle":16`, `"handle":0`, 1),
		"missing exit permits":    string(probeCapture(t, "nft-lab-probe-window.json")),
	} {
		t.Run(name, func(t *testing.T) {
			if mutated == data {
				t.Fatal("fixture mutation did not apply")
			}
			sealed, state, err := verifyHopProbePolicy([]byte(mutated), testPermits, destination, true)
			if !errors.Is(err, ErrHopProbePolicy) || sealed != nil || state != (hopProbePolicyState{}) {
				t.Fatalf("invalid policy returned sealed rules %t and state %+v: %v", sealed != nil, state, err)
			}
		})
	}
}

func TestHopProbePolicyRejectsExitPermitAfterProbe(t *testing.T) {
	data := hopProbePolicyFixture(t, "nft-lab-probe-window.json")
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	exit, probe := -1, -1
	for i, object := range doc.Nftables {
		if raw, ok := object["rule"]; ok {
			var rule nftHopRule
			if err := json.Unmarshal(raw, &rule); err != nil {
				t.Fatal(err)
			}
			switch rule.Handle {
			case 40:
				exit = i
			case 16:
				probe = i
			}
		}
	}
	if exit < 0 || probe <= exit {
		t.Fatal("expected the output exit permit before the probe permit in the fixture")
	}
	doc.Nftables[probe], doc.Nftables[exit] = doc.Nftables[exit], doc.Nftables[probe]
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := verifyHopProbePolicy(data, testPermits, netip.MustParseAddr(managedProbeIP), true); !errors.Is(err, ErrHopProbePolicy) {
		t.Fatalf("exit permit after the probe permit was accepted: %v", err)
	}
}

func TestHopProbePolicyExpired(t *testing.T) {
	data := hopProbePolicyFixture(t, "nft-lab-probe-expired.json")
	destination := netip.MustParseAddr(managedProbeIP)
	if _, _, err := verifyHopProbePolicy(data, testPermits, destination, true); !errors.Is(err, ErrHopProbePolicy) {
		t.Fatalf("expired probe accepted as active: %v", err)
	}
	if _, _, err := verifyHopProbePolicy(data, testPermits, destination, false); err != nil {
		t.Fatalf("expired cleanup policy refused: %v", err)
	}
}

func TestHopProbePolicyRuleIdentity(t *testing.T) {
	before := hopProbePolicyState{
		permits: hopPermitState{input: 41, output: 40, packets: 3},
		probe:   probeRuleHandles{input: 17, output: 16},
	}
	after := before
	after.permits.packets += 10
	if !before.sameRules(after) {
		t.Fatal("counter update changed rule identity")
	}
	for name, change := range map[string]func(*hopProbePolicyState){
		"exit input":   func(s *hopProbePolicyState) { s.permits.input++ },
		"exit output":  func(s *hopProbePolicyState) { s.permits.output++ },
		"probe input":  func(s *hopProbePolicyState) { s.probe.input++ },
		"probe output": func(s *hopProbePolicyState) { s.probe.output++ },
	} {
		t.Run(name, func(t *testing.T) {
			changed := before
			change(&changed)
			if before.sameRules(changed) {
				t.Fatal("changed rule identity was accepted")
			}
		})
	}
}

func TestHopProbePolicyReadback(t *testing.T) {
	data := hopProbePolicyFixture(t, "nft-lab-probe-window.json")
	destination := netip.MustParseAddr(managedProbeIP)
	readErr := errors.New("ruleset read failed")
	for _, tt := range []struct {
		name, baseline string
		readErr        error
		wantDrift      bool
	}{
		{name: "recorded baseline"},
		{name: "different session baseline", baseline: "different", wantDrift: true},
		{name: "read failure", readErr: readErr, wantDrift: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, nft, hop := hopPermitFixture(t)
			f := b.firewall
			reads, applied := 0, len(nft.applied)
			f.list = func(_ context.Context, namespace string) ([]byte, error) {
				if namespace != hop {
					t.Fatalf("unexpected namespace read: %s", namespace)
				}
				reads++
				return data, tt.readErr
			}
			b.manager.mu.Lock()
			defer b.manager.mu.Unlock()
			if tt.baseline != "" {
				f.baseline[hop] = tt.baseline
			}

			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := f.requireHopProbePolicyLocked(ctx, hop, testPermits, destination, true); !errors.Is(err, context.Canceled) || reads != 0 || f.isDrifted(hop) {
				t.Fatalf("pre-cancelled request altered readback state: %v", err)
			}
			ctx = context.Background()
			if _, err := f.requireHopProbePolicyLocked(ctx, "egresslab-hop-ffffffffffffffff", testPermits, destination, true); err == nil || reads != 0 {
				t.Fatalf("unowned hop reached readback: %v", err)
			}
			state, err := f.requireHopProbePolicyLocked(ctx, hop, testPermits, destination, true)
			if tt.wantDrift {
				if !errors.Is(err, ErrFirewallDrift) || state != (hopProbePolicyState{}) || !f.isDrifted(hop) ||
					tt.readErr != nil && !errors.Is(err, tt.readErr) {
					t.Fatalf("did not fail closed: %+v %v", state, err)
				}
				if _, err := f.requireHopProbePolicyLocked(ctx, hop, testPermits, destination, true); !errors.Is(err, ErrFirewallDrift) || reads != 1 {
					t.Fatalf("a drifted hop was read again: %v", err)
				}
			} else if err != nil || state.permits.packets != 3 || f.isDrifted(hop) {
				t.Fatalf("valid session readback refused: %+v %v", state, err)
			}
			if reads != 1 || len(nft.applied) != applied {
				t.Fatal("verification performed unexpected firewall operations")
			}
		})
	}
}
