package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/agent"
)

type recoveryFixture struct {
	items []agent.LabRecoveryItem
	err   error
	t     *testing.T
}

func (f recoveryFixture) Scan(context.Context) ([]agent.LabRecoveryItem, error) {
	return f.items, f.err
}

func (f recoveryFixture) Clean(context.Context) ([]agent.LabRecoveryItem, error) {
	f.t.Fatal("maintenance scan attempted cleanup")
	return nil, nil
}

func TestRequireEmpty(t *testing.T) {
	f := recoveryFixture{t: t}
	if err := scanWithPolicy(t.Context(), f, false, true); err != nil {
		t.Fatal(err)
	}
	f.items = []agent.LabRecoveryItem{{Kind: "underlay_table", Name: "leftover"}}
	if err := scanWithPolicy(t.Context(), f, false, true); err == nil || !strings.Contains(err.Error(), "1 managed resources remain") {
		t.Fatalf("leftover underlay table: %v", err)
	}
	f.err = errors.New("scan failed")
	if err := scanWithPolicy(t.Context(), f, false, true); !errors.Is(err, f.err) {
		t.Fatalf("scan error lost: %v", err)
	}
	if err := runWithOutput(true, true, false); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("accepted a maintenance scan with deletion: %v", err)
	}
}

type scriptedRecovery struct {
	scans    [][]agent.LabRecoveryItem
	removed  []agent.LabRecoveryItem
	cleanErr error
	cleaned  int
}

func (s *scriptedRecovery) Scan(context.Context) ([]agent.LabRecoveryItem, error) {
	items := s.scans[0]
	s.scans = s.scans[1:]
	return items, nil
}

func (s *scriptedRecovery) Clean(context.Context) ([]agent.LabRecoveryItem, error) {
	s.cleaned++
	return s.removed, s.cleanErr
}

func TestDeleteFailsWhileResourcesRemain(t *testing.T) {
	orphan := agent.LabRecoveryItem{Kind: "namespace", Name: "egresslab-lab-00000000000000a1", State: agent.LabStateOrphan}
	table := agent.LabRecoveryItem{Kind: "underlay_table", Name: "egresslab_ul_00000000000000a1", State: agent.LabStateOrphanTable}
	wireguard := agent.LabRecoveryItem{Kind: "namespace", Name: "egresslab-lab-00000000000000a2", State: agent.LabStateOrphan}
	keptOnPurpose := errors.New("egresslab-lab-00000000000000a2: live tunnel")

	for _, tc := range []struct {
		name      string
		recovery  *scriptedRecovery
		remaining int
	}{
		{"everything removed", &scriptedRecovery{scans: [][]agent.LabRecoveryItem{{orphan}, nil}, removed: []agent.LabRecoveryItem{orphan}}, 0},
		{"underlay table kept", &scriptedRecovery{scans: [][]agent.LabRecoveryItem{{orphan, table}, {table}},
			removed: []agent.LabRecoveryItem{orphan}}, 1},
		{"WireGuard namespace kept", &scriptedRecovery{scans: [][]agent.LabRecoveryItem{{orphan, wireguard}, {wireguard}},
			removed: []agent.LabRecoveryItem{orphan}, cleanErr: keptOnPurpose}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := scanWithPolicy(t.Context(), tc.recovery, true, false)
			if tc.recovery.cleaned != 1 {
				t.Fatalf("cleaned %d times", tc.recovery.cleaned)
			}
			if tc.remaining == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "recovery incomplete: 1 managed resources remain") {
				t.Fatalf("incomplete recovery: %v", err)
			}
			if tc.recovery.cleanErr != nil && !errors.Is(err, tc.recovery.cleanErr) {
				t.Fatalf("cleanup error lost: %v", err)
			}
		})
	}
}
