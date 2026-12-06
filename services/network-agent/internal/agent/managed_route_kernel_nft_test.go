package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

func (k *routeKernel) nftRun(_ context.Context, ns, script string, check bool) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	if check {
		return nil
	}

	skip, err := k.inject(ns + " nft " + strings.SplitN(script, "\n", 2)[0])
	if skip {
		return err
	}

	if applyErr := k.applyNFT(ns, script); applyErr != nil {
		k.t.Error(applyErr)
		return applyErr
	}

	return err
}

// applyNFT changes ns's ruleset as script does: the seal, the hop permits, or a window opened or closed.
func (k *routeKernel) applyNFT(ns, script string) error {
	switch {
	case strings.Contains(script, "create table"):
		k.rulesets[ns] = sealedRulesetFixture(k.t)

	case strings.Contains(script, "counter accept"):
		p, err := scriptPermits(script)
		if err != nil {
			return err
		}

		for _, object := range permitListing(p, 0) {
			k.rulesets[ns] = withObject(k.t, k.rulesets[ns], object)
		}

	case strings.HasPrefix(script, "add set"):
		window, err := windowCapture(k.t, script)
		if err != nil {
			return err
		}

		k.windows[ns] = window
		k.opened[ns]++

	case strings.HasPrefix(script, "delete rule"):
		delete(k.windows, ns)

	default:
		return fmt.Errorf("unexpected nft script in %s: %s", ns, script)
	}

	return nil
}

func (k *routeKernel) nftList(_ context.Context, ns string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.calls++
	k.trace = append(k.trace, "read ruleset "+ns)

	ruleset, exists := k.rulesets[ns]
	if !exists || !k.present[ns] {
		return nil, errors.New("no ruleset")
	}

	if window, open := k.windows[ns]; open {
		return window, nil
	}

	// The permit's counter, the only one in the ruleset, as the exit's packets left it.
	return bytes.ReplaceAll(encodeRuleset(k.t, ruleset), []byte(`"counter":{"bytes":0,"packets":0}`),
		fmt.Appendf(nil, `"counter":{"bytes":%d,"packets":%d}`, 148*k.crossed, k.crossed)), nil
}

func (k *routeKernel) rootRun(_ context.Context, script string, check bool) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	fields := strings.Fields(script)
	if len(fields) < 4 {
		return nil
	}

	// "create table" refuses an existing table, at nft's check already.
	if _, exists := k.tables[fields[3]]; exists && fields[0] == "create" {
		return errors.New("Could not process rule: File exists")
	}

	if check {
		return nil
	}

	skip, err := k.inject(strings.Join(fields[:4], " "))
	if skip {
		return err
	}

	switch fields[0] {
	case "create":
		k.tables[fields[3]] = script
	case "delete":
		delete(k.tables, fields[3])
	}

	return err
}

func (k *routeKernel) rootList(_ context.Context, table string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.calls++
	k.trace = append(k.trace, "read table "+table)

	script, exists := k.tables[table]
	if !exists {
		return nil, errors.New("no such table")
	}

	mark, err := scriptMark(script)
	if err != nil {
		return nil, err
	}

	if strings.HasPrefix(table, exitDropTablePrefix) {
		return []byte(exitDropListing(table, int(mark), "")), nil
	}

	_, rest, _ := strings.Cut(script, "ip daddr ")
	fields := strings.Fields(rest)

	return underlayListingFor(k.t, table, fields[0]+":"+fields[3], mark, "accept"), nil
}

// scriptPermits reads the two permit rules back from their script.
func scriptPermits(script string) (hopPermits, error) {
	lines := strings.Split(script, "\n")

	var mark uint32
	var exit, entry string
	var port uint16

	if _, err := fmt.Sscanf(lines[0], `add rule inet egresslab_lab output oifname "wg0" meta mark 0x%x ip daddr %s udp dport %d counter accept`,
		&mark, &exit, &port); err != nil {
		return hopPermits{}, fmt.Errorf("output permit %q: %w", lines[0], err)
	}

	if len(lines) < 2 {
		return hopPermits{}, errors.New("input permit missing")
	}

	if _, err := fmt.Sscanf(lines[1], `add rule inet egresslab_lab input iifname "wg0" ip saddr %s udp sport %d ip daddr %s accept`,
		&exit, &port, &entry); err != nil {
		return hopPermits{}, fmt.Errorf("input permit %q: %w", lines[1], err)
	}

	exitAddr, err := netip.ParseAddrPort(fmt.Sprintf("%s:%d", exit, port))
	if err != nil {
		return hopPermits{}, err
	}

	entryAddr, err := netip.ParseAddr(entry)

	return hopPermits{mark: mark, exit: exitAddr, entry: entryAddr}, err
}

// windowCapture is the lab's listing, captured from a kernel, while the window script is open.
func windowCapture(t *testing.T, script string) ([]byte, error) {
	if traffic, _ := managedTrafficRules(trafficCaptureUID); script == traffic {
		return probeCapture(t, "nft-lab-traffic-active.json"), nil
	}

	if script == managedProbeRules() {
		return probeCapture(t, "nft-lab-probe-window.json"), nil
	}

	for _, source := range testManagedHTTPSources(t) {
		if rules, err := managedProbeRulesFor(source.destination); err == nil && script == rules {
			return probeCaptureForDestination(t, source.destination), nil
		}
	}

	return nil, fmt.Errorf("unexpected window script: %s", script)
}
