package agent

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// A double-hop route's exit socket lives in the hop namespace and reaches its server through the entry
// tunnel. The VM namespace drops every packet with the exit's mark, so an exit link created in the
// wrong namespace sends nothing straight to the exit server (docs/ROUTE-TOPOLOGY.md).
const exitDropTablePrefix = "egresslab_xd_"

func exitDropTableName(lab string) (string, error) {
	if !labNamePattern.MatchString(lab) {
		return "", errors.New("invalid lab namespace name")
	}

	return exitDropTablePrefix + strings.TrimPrefix(lab, labNamespacePrefix), nil
}

func exitDropRules(table string, mark uint32) (string, error) {
	if id, ours := rootTableID(table); !ours || table != exitDropTablePrefix+id || mark == 0 {
		return "", errors.New("invalid exit drop parameters")
	}

	return fmt.Sprintf(`create table inet %[1]s
add chain inet %[1]s output { type filter hook output priority 0; policy accept; }
add rule inet %[1]s output meta mark 0x%08[2]x drop
`, table, mark), nil
}

func verifyExitDropRuleset(data []byte, table string, mark uint32) error {
	rules, err := rootTableRules(data, table)
	if err != nil {
		return err
	}

	if len(rules) != 1 {
		return fmt.Errorf("exit drop table %s must hold one rule", table)
	}

	matches, verdict := ruleMatches(rules[0])
	if verdict != "drop" || len(matches) != 1 || matches["meta:mark"] != strconv.FormatUint(uint64(mark), 10) {
		return fmt.Errorf("exit drop table %s does not drop the exit mark", table)
	}

	return nil
}

// installExitDropLocked runs before the exit link exists. The caller must hold manager.mu exclusively.
func (l *VPNEgressLab) installExitDropLocked(ctx context.Context, table string, mark uint32) error {
	script, err := exitDropRules(table, mark)
	if err != nil {
		return err
	}

	return l.rootNFT.apply(ctx, script)
}

// The caller must hold manager.mu.
func (l *VPNEgressLab) verifyExitDropLocked(ctx context.Context, table string, mark uint32) error {
	l.manager.rootPolicyMu.Lock()
	defer l.manager.rootPolicyMu.Unlock()

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	data, err := l.rootNFT.list(commandCtx, table)
	if err != nil {
		return fmt.Errorf("read back exit drop table: %w", err)
	}

	return verifyExitDropRuleset(data, table, mark)
}
