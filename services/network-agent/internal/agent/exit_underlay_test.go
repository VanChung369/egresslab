package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

const testExitMark = 0x5199

func exitDropListing(table string, mark int, extra string) string {
	return fmt.Sprintf(`{"nftables": [{"metainfo": {"version": "1.0.9"}},
  {"table": {"family": "inet", "name": "%[1]s", "handle": 7}},
  {"chain": {"family": "inet", "table": "%[1]s", "name": "output", "handle": 1, "type": "filter",
    "hook": "output", "prio": 0, "policy": "accept"}},
  {"rule": {"family": "inet", "table": "%[1]s", "chain": "output", "handle": 2,
    "expr": [{"match": {"op": "==", "left": {"meta": {"key": "mark"}}, "right": %[2]d}}, {"drop": null}]}}%[3]s]}`,
		table, mark, extra)
}

func TestExitDropTable(t *testing.T) {
	table, err := exitDropTableName("egresslab-lab-0123456789abcdef")
	if err != nil || table != "egresslab_xd_0123456789abcdef" {
		t.Fatalf("table %q %v", table, err)
	}

	if _, err := exitDropTableName("egresslab-hop-0123456789abcdef"); err == nil {
		t.Fatal("exit drop table named after a hop namespace")
	}

	script, err := exitDropRules(table, testExitMark)
	if err != nil || !strings.Contains(script, "meta mark 0x00005199 drop") || strings.Contains(script, "accept\n") {
		t.Fatalf("script %q %v", script, err)
	}

	for _, bad := range []struct {
		table string
		mark  uint32
	}{{"egresslab_ul_0123456789abcdef", testExitMark}, {"egresslab_xd_x; flush ruleset", testExitMark}, {table, 0}} {
		if _, err := exitDropRules(bad.table, bad.mark); err == nil {
			t.Errorf("rules for %+v", bad)
		}
	}

	if err := verifyExitDropRuleset([]byte(exitDropListing(table, testExitMark, "")), table, testExitMark); err != nil {
		t.Fatal(err)
	}

	extraRule := fmt.Sprintf(`, {"rule": {"family": "inet", "table": "%s", "chain": "output", "handle": 3,
    "expr": [{"accept": null}]}}`, table)

	for name, listing := range map[string]string{
		"another mark":   exitDropListing(table, testExitMark+1, ""),
		"another table":  exitDropListing("egresslab_xd_00000000000000ff", testExitMark, ""),
		"an extra rule":  exitDropListing(table, testExitMark, extraRule),
		"a drop policy":  strings.Replace(exitDropListing(table, testExitMark, ""), `"policy": "accept"`, `"policy": "drop"`, 1),
		"an accept rule": strings.Replace(exitDropListing(table, testExitMark, ""), `{"drop": null}`, `{"accept": null}`, 1),
		"an ip chain":    strings.Replace(exitDropListing(table, testExitMark, ""), `{"chain": {"family": "inet"`, `{"chain": {"family": "ip"`, 1),
		"a sibling key":  strings.Replace(exitDropListing(table, testExitMark, ""), `{"rule": {`, `{"comment": "x", "rule": {`, 1),
		"a string mark":  strings.Replace(exitDropListing(table, testExitMark, ""), fmt.Sprintf(`"right": %d`, testExitMark), fmt.Sprintf(`"right": "%d"`, testExitMark), 1),
	} {
		if err := verifyExitDropRuleset([]byte(listing), table, testExitMark); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestExitDropTableInstallAndReadBack(t *testing.T) {
	const table = "egresslab_xd_0123456789abcdef"

	var applied []string
	listing := exitDropListing(table, testExitMark, "")

	l := &VPNEgressLab{manager: newNetNSLabManager(nil, nil, nil), rootNFT: underlayNFT{
		run: func(_ context.Context, script string, check bool) error {
			if !check {
				applied = append(applied, script)
			}
			return nil
		},
		list: func(_ context.Context, name string) ([]byte, error) {
			if name != table {
				return nil, fmt.Errorf("no table %s", name)
			}
			return []byte(listing), nil
		},
	}}

	ctx := context.Background()

	if err := l.installExitDropLocked(ctx, table, testExitMark); err != nil || len(applied) != 1 {
		t.Fatalf("install: %v %q", err, applied)
	}

	if err := l.verifyExitDropLocked(ctx, table, testExitMark); err != nil {
		t.Fatal(err)
	}

	listing = exitDropListing(table, testExitMark+1, "")
	if err := l.verifyExitDropLocked(ctx, table, testExitMark); err == nil {
		t.Fatal("a changed drop table accepted")
	}
}

func TestRecoveryReportsExitDropTables(t *testing.T) {
	listing := `{"nftables": [{"table": {"family": "inet", "name": "egresslab_xd_00000000000000a1"}},
  {"table": {"family": "inet", "name": "egresslab_ul_00000000000000a1"}},
  {"table": {"family": "inet", "name": "egresslab_xd_short"}},
  {"table": {"family": "ip", "name": "egresslab_xd_00000000000000a2"}}]}`

	tables, err := underlayTablesFromJSON([]byte(listing))
	if err != nil || strings.Join(tables, ",") != "egresslab_xd_00000000000000a1,egresslab_ul_00000000000000a1" {
		t.Fatalf("tables %v %v", tables, err)
	}

	f := newRecoveryFixture(t)
	f.present["egresslab-hop-00000000000000ee"] = true
	f.tables = append(f.tables, "egresslab_xd_00000000000000ee", "egresslab_xd_00000000000000ef")

	items, err := f.recovery.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	got := states(items)
	if got["egresslab_xd_00000000000000ee"] != LabStateKeptTable || got["egresslab_xd_00000000000000ef"] != LabStateOrphanTable {
		t.Fatalf("scan: %v", got)
	}
}
