package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

var testPermits = hopPermits{
	mark:  testExitMark,
	exit:  netip.MustParseAddrPort("203.0.113.9:51820"),
	entry: netip.MustParseAddr("10.64.0.2"),
}

// permitListing is how nft lists the permits, written by hand from nft's JSON format.
func permitListing(p hopPermits, packets int) [2]string {
	return [2]string{
		fmt.Sprintf(`{"rule": {"family": "inet", "table": "egresslab_lab", "chain": "output", "handle": 40, "expr": [
  {"match": {"op": "==", "left": {"meta": {"key": "oifname"}}, "right": "wg0"}},
  {"match": {"op": "==", "left": {"meta": {"key": "mark"}}, "right": %d}},
  {"match": {"op": "==", "left": {"payload": {"protocol": "ip", "field": "daddr"}}, "right": "%s"}},
  {"match": {"op": "==", "left": {"payload": {"protocol": "udp", "field": "dport"}}, "right": %d}},
  {"counter": {"packets": %d, "bytes": %d}}, {"accept": null}]}}`, p.mark, p.exit.Addr(), p.exit.Port(), packets, packets*148),
		fmt.Sprintf(`{"rule": {"family": "inet", "table": "egresslab_lab", "chain": "input", "handle": 41, "expr": [
  {"match": {"op": "==", "left": {"meta": {"key": "iifname"}}, "right": "wg0"}},
  {"match": {"op": "==", "left": {"payload": {"protocol": "ip", "field": "saddr"}}, "right": "%s"}},
  {"match": {"op": "==", "left": {"payload": {"protocol": "udp", "field": "sport"}}, "right": %d}},
  {"match": {"op": "==", "left": {"payload": {"protocol": "ip", "field": "daddr"}}, "right": "%s"}},
  {"accept": null}]}}`, p.exit.Addr(), p.exit.Port(), p.entry),
	}
}

// hopPermitFixture is a sealed hop namespace whose fake nft adds the permits.
func hopPermitFixture(t *testing.T) (*SealedLabBackend, *fakeKernel, string) {
	t.Helper()

	b, _, nft := sealedBackendFixture(t)

	lab, err := b.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	hop, err := createHop(t, b, lab)
	if err != nil {
		t.Fatal(err)
	}

	base := b.firewall.run

	b.firewall.run = func(ctx context.Context, namespace, script string, check bool) error {
		switch {
		case check:
			return nil
		case strings.Contains(script, "counter accept"):
			nft.applied = append(nft.applied, script)
			listing := permitListing(testPermits, 0)
			nft.ruleset = withObject(t, withObject(t, nft.ruleset, listing[0]), listing[1])
			return nil
		}

		return base(ctx, namespace, script, check)
	}

	return b, nft, hop
}

func TestHopPermitsLifecycle(t *testing.T) {
	b, nft, hop := hopPermitFixture(t)
	ctx := context.Background()

	b.manager.mu.Lock()
	defer b.manager.mu.Unlock()

	if err := b.firewall.installHopPermitsLocked(ctx, hop, testPermits); err != nil {
		t.Fatal(err)
	}

	want := "add rule inet egresslab_lab output oifname \"wg0\" meta mark 0x00005199 ip daddr 203.0.113.9 udp dport 51820 counter accept\n" +
		"add rule inet egresslab_lab input iifname \"wg0\" ip saddr 203.0.113.9 udp sport 51820 ip daddr 10.64.0.2 accept\n"
	if got := nft.applied[len(nft.applied)-1]; got != want {
		t.Fatalf("script:\n%s\nwant:\n%s", got, want)
	}

	listing := permitListing(testPermits, 3)
	nft.ruleset = withObject(t, withObject(t, sealedRulesetFixture(t), listing[0]), listing[1])

	if packets, err := b.firewall.requireHopPolicyLocked(ctx, hop, testPermits); err != nil || packets != 3 {
		t.Fatalf("readback: %d %v", packets, err)
	}
}

func TestHopPermitsRefusedOutsideASealedHop(t *testing.T) {
	b, nft, hop := hopPermitFixture(t)
	ctx := context.Background()

	lab, _ := labOfHop(hop)
	wrongEntry := testPermits
	wrongEntry.entry = netip.MustParseAddr("fd00::2")

	b.manager.mu.Lock()
	defer b.manager.mu.Unlock()

	applied := len(nft.applied)

	for name, install := range map[string]func() error{
		"a lab": func() error { return b.firewall.installHopPermitsLocked(ctx, lab, testPermits) },
		"no mark": func() error {
			return b.firewall.installHopPermitsLocked(ctx, hop, hopPermits{exit: testPermits.exit, entry: testPermits.entry})
		},
		"an IPv6 entry": func() error { return b.firewall.installHopPermitsLocked(ctx, hop, wrongEntry) },
		"an unowned hop": func() error {
			return b.firewall.installHopPermitsLocked(ctx, "egresslab-hop-00000000000000ff", testPermits)
		},
		"a drifted policy": func() error {
			nft.ruleset = withObject(t, nft.ruleset, extraICMPRule)
			return b.firewall.installHopPermitsLocked(ctx, hop, testPermits)
		},
	} {
		if err := install(); err == nil {
			t.Errorf("permits installed in %s", name)
		}
	}

	if len(nft.applied) != applied {
		t.Fatalf("scripts applied: %q", nft.applied[applied:])
	}
}

func TestHopPolicyDriftIsRefused(t *testing.T) {
	listing := permitListing(testPermits, 0)
	noCounter := strings.Replace(listing[0], `{"counter": {"packets": 0, "bytes": 0}}, `, "", 1)
	inputCounter := strings.Replace(listing[1], `{"accept": null}`, `{"counter": {"packets": 0, "bytes": 0}}, {"accept": null}`, 1)
	otherMark := strings.Replace(listing[0], "20889", "20890", 1)

	for name, extra := range map[string][]string{
		"no permits":                {},
		"only the output permit":    {listing[0]},
		"a rule after a permit":     {listing[0], listing[1], extraICMPRule},
		"an output without counter": {noCounter, listing[1]},
		"a counted input":           {listing[0], inputCounter},
		"another mark":              {otherMark, listing[1]},
		"a permit twice":            {listing[0], listing[1], strings.Replace(listing[1], `"handle": 41`, `"handle": 42`, 1)},
	} {
		t.Run(name, func(t *testing.T) {
			b, nft, hop := hopPermitFixture(t)

			doc := sealedRulesetFixture(t)
			for _, object := range extra {
				doc = withObject(t, doc, object)
			}

			nft.ruleset = doc

			b.manager.mu.Lock()
			defer b.manager.mu.Unlock()

			if _, err := b.firewall.requireHopPolicyLocked(context.Background(), hop, testPermits); !errors.Is(err, ErrFirewallDrift) {
				t.Fatalf("readback: %v", err)
			}

			if !b.firewall.isDrifted(hop) {
				t.Fatal("not marked drifted")
			}
		})
	}
}

func TestHopPolicyRefusesMalformedObjects(t *testing.T) {
	listing := permitListing(testPermits, 0)
	siblingKey := strings.Replace(listing[1], `{"rule": {`, `{"comment": "x", "rule": {`, 1)
	counterKey := strings.Replace(listing[0], `"bytes": 0}`, `"bytes": 0, "extra": 1}`, 1)

	for name, extra := range map[string][]string{
		"a permit with a sibling key": {listing[0], siblingKey},
		"a counter with an extra key": {counterKey, listing[1]},
		"a counter without bytes":     {strings.Replace(listing[0], `, "bytes": 0}`, `}`, 1), listing[1]},
		"a negative byte count":       {strings.Replace(listing[0], `"bytes": 0`, `"bytes": -1`, 1), listing[1]},
		"a quoted packet count":       {strings.Replace(listing[0], `"packets": 0`, `"packets": "0"`, 1), listing[1]},
		"an upper-case counter key":   {strings.Replace(listing[0], `"packets": 0`, `"PACKETS": 0`, 1), listing[1]},
		"a null packet count":         {strings.Replace(listing[0], `"packets": 0`, `"packets": null`, 1), listing[1]},
		"a fractional byte count":     {strings.Replace(listing[0], `"bytes": 0`, `"bytes": 0.5`, 1), listing[1]},
	} {
		t.Run(name, func(t *testing.T) {
			doc := sealedRulesetFixture(t)
			for _, object := range extra {
				doc = withObject(t, doc, object)
			}

			if _, _, err := stripHopPermits(encodeRuleset(t, doc), testPermits); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}
