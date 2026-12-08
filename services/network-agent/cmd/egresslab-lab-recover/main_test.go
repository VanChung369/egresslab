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
	if err := runWithPolicy(true, true); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("accepted a maintenance scan with deletion: %v", err)
	}
}
