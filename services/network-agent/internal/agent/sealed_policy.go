package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// intendedSealedRules is written out, not learned from the kernel, in labRulesetFingerprint's canonical
// form and order (testdata/nft-lab-sealed-v2.json, nft 1.0.9). An nft that prints an equivalent rule
// differently is refused: fail closed.
var intendedSealedRules = map[string][]string{
	"input": {
		`[{"match":{"left":{"meta":{"key":"nfproto"}},"op":"==","right":"ipv6"}},{"drop":null}]`,
		`[{"match":{"left":{"meta":{"key":"iifname"}},"op":"==","right":"lo"}},{"accept":null}]`,
	},
	"output": {
		`[{"match":{"left":{"meta":{"key":"nfproto"}},"op":"==","right":"ipv6"}},{"drop":null}]`,
		`[{"match":{"left":{"payload":{"field":"dport","protocol":"udp"}},"op":"==","right":53}},{"drop":null}]`,
		`[{"match":{"left":{"payload":{"field":"dport","protocol":"tcp"}},"op":"==","right":53}},{"drop":null}]`,
		`[{"match":{"left":{"payload":{"field":"dport","protocol":"tcp"}},"op":"==","right":853}},{"drop":null}]`,
		`[{"match":{"left":{"payload":{"field":"dport","protocol":"udp"}},"op":"==","right":853}},{"drop":null}]`,
		`[{"match":{"left":{"meta":{"key":"oifname"}},"op":"==","right":"lo"}},{"accept":null}]`,
	},
	"forward": {},
}

// verifySealedPolicy leaves the table and the base chains to labRulesetFingerprint.
func verifySealedPolicy(data []byte) error {
	fingerprint, err := labRulesetFingerprint(data)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrFirewallDrift, err)
	}

	actual := make(map[string][]string)

	for _, line := range strings.Split(fingerprint, "\n") {
		chain, expr, ok := strings.Cut(line, " ")
		if !ok {
			return fmt.Errorf("%w: unreadable rule", ErrFirewallDrift)
		}

		if _, known := intendedSealedRules[chain]; !known {
			return fmt.Errorf("%w: unexpected chain %s", ErrFirewallDrift, chain)
		}

		actual[chain] = append(actual[chain], expr)
	}

	for chain, expected := range intendedSealedRules {
		if !slices.Equal(actual[chain], expected) {
			return fmt.Errorf("%w: unexpected %s rules", ErrFirewallDrift, chain)
		}
	}

	return nil
}

// A mismatch with the session baseline or the intended policy marks the namespace drifted.
// The caller must hold manager.mu.
func (f *LabFirewall) requireSealedPolicyLocked(ctx context.Context, name string) error {
	if err := f.requireVerifiedLocked(ctx, name); err != nil {
		return err
	}

	if f.list == nil {
		return errors.New("kernel firewall readback unavailable")
	}

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	data, err := f.list(commandCtx, name)
	if err == nil {
		err = verifySealedPolicy(data)
	}

	if err != nil {
		f.markDrifted(name)

		if errors.Is(err, ErrFirewallDrift) {
			return err
		}

		return fmt.Errorf("%w: %w", ErrFirewallDrift, err)
	}

	return nil
}
