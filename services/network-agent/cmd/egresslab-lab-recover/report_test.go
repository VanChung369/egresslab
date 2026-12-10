package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/agent"
)

func decodeReport(t *testing.T, out []byte) recoveryReport {
	t.Helper()

	var keys map[string]json.RawMessage
	if err := json.Unmarshal(out, &keys); err != nil {
		t.Fatalf("not JSON: %q", out)
	}
	got := slices.Sorted(maps.Keys(keys))
	want := []string{"activation_allowed", "inventory_empty", "items", "recovery_required", "reservation_release_allowed"}
	if !slices.Equal(got, want) {
		t.Fatalf("report keys %v", got)
	}
	if string(keys["items"]) == "null" {
		t.Fatal("items is null")
	}

	var report recoveryReport
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func TestRecoveryReportGrantsNothing(t *testing.T) {
	items := []agent.LabRecoveryItem{
		{Kind: "underlay_table", Name: "egresslab_ul_0123456789abcdef", State: agent.LabStateOrphanTable},
		{Kind: "namespace", Name: "egresslab-lab-0123456789abcdef", State: agent.LabStateActive, Detail: "owner pid 42 is running"},
	}

	for _, tc := range []struct {
		name         string
		items        []agent.LabRecoveryItem
		requireEmpty bool
		refused      bool
	}{
		{"empty", nil, false, false},
		{"empty, required empty", []agent.LabRecoveryItem{}, true, false},
		{"leftovers", items, false, false},
		{"leftovers, required empty", items, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := scanJSON(t.Context(), recoveryFixture{t: t, items: tc.items}, tc.requireEmpty, &out)
			if tc.refused != (err != nil) {
				t.Fatalf("refused %v: %v", tc.refused, err)
			}
			if tc.refused && !strings.Contains(err.Error(), "2 managed resources remain") {
				t.Fatalf("refusal: %v", err)
			}

			report := decodeReport(t, out.Bytes())
			want := recoveryReport{InventoryEmpty: len(tc.items) == 0, Items: tc.items, RecoveryRequired: len(tc.items) != 0}
			if want.Items == nil {
				want.Items = []agent.LabRecoveryItem{}
			}
			if !reflect.DeepEqual(report, want) {
				t.Fatalf("report %+v, want %+v", report, want)
			}
		})
	}
}

func TestRecoveryReportNeedsAScan(t *testing.T) {
	scanErr := errors.New("nft list tables: exit status 1")
	var out bytes.Buffer
	if err := scanJSON(t.Context(), recoveryFixture{t: t, err: scanErr}, false, &out); !errors.Is(err, scanErr) {
		t.Fatalf("scan error lost: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("a failed scan printed %q", out.Bytes())
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := scanJSON(ctx, recoveryFixture{t: t}, false, &out); err == nil || out.Len() != 0 {
		t.Fatalf("an expired scan printed %q: %v", out.Bytes(), err)
	}
}

func TestJSONCannotDelete(t *testing.T) {
	if err := checkModes(true, false, true); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("accepted -json with -delete: %v", err)
	}
	if err := runWithOutput(true, false, true); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("ran -json with -delete: %v", err)
	}
	for _, modes := range [][3]bool{{false, false, true}, {false, true, true}, {true, false, false}, {false, true, false}} {
		if err := checkModes(modes[0], modes[1], modes[2]); err != nil {
			t.Fatalf("%v refused: %v", modes, err)
		}
	}
}
