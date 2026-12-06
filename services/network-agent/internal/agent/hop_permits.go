package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
)

var errHopPermits = errors.New("invalid hop permits")

// hopPermits are the exit tunnel's two rules in its hop namespace, after the sealed rules: out on wg0
// with the exit's mark to its pinned endpoint, counted so the exit's first handshake shows it went
// through the entry tunnel; in on wg0 from that endpoint to the entry tunnel's address. No ct state
// rule. Like the probe window they are never recorded in the session baseline, so a Reconcile cannot
// bring them back. Their listed form is written out, not read from nft, and is not yet confirmed
// against a real kernel: a different listing refuses the route.
type hopPermits struct {
	mark  uint32
	exit  netip.AddrPort
	entry netip.Addr
}

func (p hopPermits) valid() bool {
	return p.mark != 0 && p.exit.Addr().Is4() && p.exit.Port() != 0 && p.entry.Is4()
}

func (p hopPermits) script() string {
	return fmt.Sprintf("add rule inet %[1]s output oifname %[2]q meta mark 0x%08[3]x ip daddr %[4]s udp dport %[5]d counter accept\n"+
		"add rule inet %[1]s input iifname %[2]q ip saddr %[4]s udp sport %[5]d ip daddr %[6]s accept\n",
		labNFTTable, labWGInterface, p.mark, p.exit.Addr(), p.exit.Port(), p.entry)
}

// listed is each permit in canonicalJSON's form, the output permit without its counter.
func (p hopPermits) listed() map[string]string {
	return map[string]string{
		"output": fmt.Sprintf(`[{"match":{"left":{"meta":{"key":"oifname"}},"op":"==","right":"%s"}},`+
			`{"match":{"left":{"meta":{"key":"mark"}},"op":"==","right":%d}},`+
			`{"match":{"left":{"payload":{"field":"daddr","protocol":"ip"}},"op":"==","right":"%s"}},`+
			`{"match":{"left":{"payload":{"field":"dport","protocol":"udp"}},"op":"==","right":%d}},{"accept":null}]`,
			labWGInterface, p.mark, p.exit.Addr(), p.exit.Port()),
		"input": fmt.Sprintf(`[{"match":{"left":{"meta":{"key":"iifname"}},"op":"==","right":"%s"}},`+
			`{"match":{"left":{"payload":{"field":"saddr","protocol":"ip"}},"op":"==","right":"%s"}},`+
			`{"match":{"left":{"payload":{"field":"sport","protocol":"udp"}},"op":"==","right":%d}},`+
			`{"match":{"left":{"payload":{"field":"daddr","protocol":"ip"}},"op":"==","right":"%s"}},{"accept":null}]`,
			labWGInterface, p.exit.Addr(), p.exit.Port(), p.entry),
	}
}

// installHopPermitsLocked adds the permits to a sealed hop namespace before the exit link exists.
// The caller must hold manager.mu exclusively.
func (f *LabFirewall) installHopPermitsLocked(ctx context.Context, hop string, p hopPermits) error {
	if !hopNamePattern.MatchString(hop) || !p.valid() {
		return errHopPermits
	}

	if err := f.requireSealedPolicyLocked(ctx, hop); err != nil {
		return err
	}

	if err := f.apply(ctx, hop, p.script()); err != nil {
		return err
	}

	_, err := f.requireHopPolicyLocked(ctx, hop, p)

	return err
}

// requireHopPolicyLocked reads back a hop namespace holding its permits: the sealed policy, equal to
// the session baseline, plus exactly the two permits, each last in its chain. It returns the output
// permit's packet count. A mismatch marks the namespace drifted. The caller must hold manager.mu.
func (f *LabFirewall) requireHopPolicyLocked(ctx context.Context, hop string, p hopPermits) (uint64, error) {
	if err := f.requireSessionHop(hop, p); err != nil {
		return 0, err
	}

	if f.isDrifted(hop) {
		return 0, fmt.Errorf("%w in %s", ErrFirewallDrift, hop)
	}

	data, err := f.readRulesetLocked(ctx, hop)
	if err != nil {
		f.markDrifted(hop)
		return 0, fmt.Errorf("%w in %s: %w", ErrFirewallDrift, hop, err)
	}

	sealed, permits, err := stripHopPermits(data, p)
	if err == nil {
		err = f.requireBaselineRuleset(hop, sealed)
	}

	if err != nil {
		f.markDrifted(hop)
		return 0, fmt.Errorf("%w in %s: %w", ErrFirewallDrift, hop, err)
	}

	return permits.packets, nil
}

func (f *LabFirewall) requireSessionHop(hop string, p hopPermits) error {
	if !hopNamePattern.MatchString(hop) || !p.valid() {
		return errHopPermits
	}

	if _, owned := f.manager.owned[hop]; !owned || !f.sealed[hop] {
		return fmt.Errorf("hop namespace %s is not sealed by this session", hop)
	}

	return nil
}

// requireBaselineRuleset: the sealed policy, as this session recorded it at the seal.
func (f *LabFirewall) requireBaselineRuleset(name string, data []byte) error {
	if err := verifySealedPolicy(data); err != nil {
		return err
	}

	fingerprint, err := labRulesetFingerprint(data)
	if err != nil {
		return err
	}

	if fingerprint != f.baseline[name] {
		return errors.New("rules were changed outside this session")
	}

	return nil
}

type hopPermitState struct {
	input, output uint64 // rule handles
	packets       uint64 // the output permit's counter
}

// stripHopPermits takes the two permits out of a readback; everything else is returned for the
// sealed-policy check. Each permit must be last in its chain.
func stripHopPermits(data []byte, p hopPermits) ([]byte, hopPermitState, error) {
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}

	var state hopPermitState

	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, state, err
	}

	listed := p.listed()
	seen := map[string]bool{}
	sealed := make([]map[string]json.RawMessage, 0, len(doc.Nftables))

	for _, object := range doc.Nftables {
		if len(object) != 1 {
			return nil, state, errors.New("unexpected nft object")
		}

		raw, isRule := object["rule"]
		if !isRule {
			sealed = append(sealed, object)
			continue
		}

		var rule nftHopRule
		if err := json.Unmarshal(raw, &rule); err != nil {
			return nil, state, err
		}

		expr, packets, err := rule.withoutCounter()
		if err != nil {
			return nil, state, err
		}

		if expected, known := listed[rule.Chain]; !known || expr != expected {
			if seen[rule.Chain] {
				return nil, state, fmt.Errorf("a rule follows the %s permit", rule.Chain)
			}

			sealed = append(sealed, object)

			continue
		}

		if err := state.record(rule, packets, seen); err != nil {
			return nil, state, err
		}
	}

	if !seen["input"] || !seen["output"] || state.input == state.output {
		return nil, state, errors.New("hop permits missing")
	}

	doc.Nftables = sealed

	rest, err := json.Marshal(doc)

	return rest, state, err
}

func (s *hopPermitState) record(rule nftHopRule, packets *uint64, seen map[string]bool) error {
	if rule.Family != "inet" || rule.Table != labNFTTable || rule.Handle == 0 || seen[rule.Chain] {
		return errors.New("unexpected hop permit")
	}

	// Only the output permit counts, and it must.
	if (rule.Chain == "output") != (packets != nil) {
		return errors.New("unexpected hop permit counter")
	}

	seen[rule.Chain] = true

	if rule.Chain == "input" {
		s.input = rule.Handle
	} else {
		s.output, s.packets = rule.Handle, *packets
	}

	return nil
}

type nftHopRule struct {
	Family string          `json:"family"`
	Table  string          `json:"table"`
	Chain  string          `json:"chain"`
	Handle uint64          `json:"handle"`
	Expr   json.RawMessage `json:"expr"`
}

// withoutCounter returns the rule's canonical expression without a counter just before its verdict,
// and that counter's packets (nil without one).
func (r nftHopRule) withoutCounter() (string, *uint64, error) {
	var expr []json.RawMessage
	if err := json.Unmarshal(r.Expr, &expr); err != nil {
		return "", nil, err
	}

	var packets *uint64

	if n := len(expr); n >= 2 {
		var statement map[string]json.RawMessage

		if json.Unmarshal(expr[n-2], &statement) == nil && statement["counter"] != nil {
			count, err := counterPackets(statement["counter"])
			if err != nil || len(statement) != 1 {
				return "", nil, errors.New("unreadable counter")
			}

			packets = &count
			expr = append(expr[:n-2], expr[n-1])
		}
	}

	joined, err := json.Marshal(expr)
	if err != nil {
		return "", nil, err
	}

	canonical, err := canonicalJSON(joined)

	return canonical, packets, err
}

// counterPackets reads exactly {"packets": N, "bytes": N}, both unsigned integers. The keys are matched
// exactly: a struct would also take "PACKETS".
func counterPackets(raw json.RawMessage) (uint64, error) {
	var fields map[string]json.RawMessage
	var packets, bytes *uint64

	if json.Unmarshal(raw, &fields) != nil || len(fields) != 2 ||
		json.Unmarshal(fields["packets"], &packets) != nil || json.Unmarshal(fields["bytes"], &bytes) != nil ||
		packets == nil || bytes == nil {
		return 0, errors.New("unreadable counter")
	}

	return *packets, nil
}
