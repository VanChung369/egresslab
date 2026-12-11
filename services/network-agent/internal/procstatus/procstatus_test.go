package procstatus

import (
	"errors"
	"strings"
	"testing"
)

const unprivilegedStatus = "Name:\tegresslab-agent\n" +
	"Uid:\t1000\t1000\t1000\t1000\n" +
	"Gid:\t1000\t1000\t1000\t1000\n" +
	"CapInh:\t0000000000000000\n" +
	"CapPrm:\t0000000000000000\n" +
	"CapEff:\t0000000000000000\n" +
	"CapBnd:\t000001ffffffffff\n" +
	"CapAmb:\t0000000000000000\n" +
	"NoNewPrivs:\t0\n"

func statusWith(status, key, value string) string {
	lines := strings.Split(status, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, key+":") {
			lines[i] = key + ":\t" + value
		}
	}
	return strings.Join(lines, "\n")
}

func statusWithout(status, key string) string {
	var kept []string
	for _, line := range strings.Split(status, "\n") {
		if !strings.HasPrefix(line, key+":") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func TestCheckAgentPrivileges(t *testing.T) {
	if err := CheckAgent(unprivilegedStatus); err != nil {
		t.Fatalf("unprivileged agent refused: %v", err)
	}

	set := func(key, value string) string { return statusWith(unprivilegedStatus, key, value) }
	without := func(key string) string { return statusWithout(unprivilegedStatus, key) }

	refused := map[string]string{
		"root":             set("Uid", "0\t0\t0\t0"),
		"real UID 0":       set("Uid", "0\t1000\t1000\t1000"),
		"effective UID 0":  set("Uid", "1000\t0\t1000\t1000"),
		"saved UID 0":      set("Uid", "1000\t1000\t0\t1000"),
		"filesystem UID 0": set("Uid", "1000\t1000\t1000\t0"),
		"real GID 0":       set("Gid", "0\t1000\t1000\t1000"),
		"effective GID 0":  set("Gid", "1000\t0\t1000\t1000"),
		"saved GID 0":      set("Gid", "1000\t1000\t0\t1000"),
		"filesystem GID 0": set("Gid", "1000\t1000\t1000\t0"),
		"short Uid":        set("Uid", "1000\t1000\t1000"),
		"long Gid":         set("Gid", "1000\t1000\t1000\t1000\t1000"),
		"signed Uid":       set("Uid", "-1\t1000\t1000\t1000"),
		"missing Uid":      without("Uid"),
		"missing Gid":      without("Gid"),
		"repeated Uid":     unprivilegedStatus + "Uid:\t0\t0\t0\t0\n",
		"CAP_NET_ADMIN":    set("CapEff", "0000000000001000"),
		"CAP_NET_RAW":      set("CapEff", "0000000000002000"),
		"CAP_SYS_ADMIN":    set("CapEff", "0000000000200000"),
		"CAP_DAC_OVERRIDE": set("CapEff", "0000000000000002"),
		"CAP_SETUID":       set("CapEff", "0000000000000080"),
		"CAP_SYS_PTRACE":   set("CapEff", "0000000000080000"),
		"full set":         set("CapEff", "000001ffffffffff"),
		"permitted":        set("CapPrm", "0000000000000002"),
		"ambient":          set("CapAmb", "0000000000001000"),
		"missing CapEff":   without("CapEff"),
		"missing CapPrm":   without("CapPrm"),
		"missing CapAmb":   without("CapAmb"),
		"garbage":          set("CapPrm", "zz"),
		"empty":            "",
	}

	for name, status := range refused {
		if err := CheckAgent(status); !errors.Is(err, ErrPrivileged) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}

	for name, status := range map[string]string{
		"inheritable": set("CapInh", "0000000000001000"),
		"no bounding": set("CapBnd", "0000000000000000"),
	} {
		if err := CheckAgent(status); err != nil {
			t.Errorf("%s: refused (%v)", name, err)
		}
	}
}

func TestCheckDroppedWorker(t *testing.T) {
	dropped := statusWith(statusWith(unprivilegedStatus, "CapBnd", "0000000000000000"), "NoNewPrivs", "1")

	if err := CheckDroppedWorker(dropped); err != nil {
		t.Fatalf("dropped worker refused: %v", err)
	}

	for name, status := range map[string]string{
		"undropped":        unprivilegedStatus,
		"bounding set":     statusWith(dropped, "CapBnd", "000001ffffffffff"),
		"inheritable":      statusWith(dropped, "CapInh", "0000000000001000"),
		"effective":        statusWith(dropped, "CapEff", "0000000000001000"),
		"new privileges":   statusWith(dropped, "NoNewPrivs", "0"),
		"no NoNewPrivs":    statusWithout(dropped, "NoNewPrivs"),
		"missing ambient":  statusWithout(dropped, "CapAmb"),
		"saved UID 0":      statusWith(dropped, "Uid", "1000\t1000\t0\t1000"),
		"filesystem GID 0": statusWith(dropped, "Gid", "1000\t1000\t1000\t0"),
	} {
		if err := CheckDroppedWorker(status); !errors.Is(err, ErrPrivileged) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
}

const (
	dedicatedUID = 61001
	dedicatedGID = 61002
)

const dedicatedStatus = "Name:\twstunnel\n" +
	"Uid:\t61001\t61001\t61001\t61001\n" +
	"Gid:\t61002\t61002\t61002\t61002\n" +
	"Groups:\t\n" +
	"CapInh:\t0000000000000000\n" +
	"CapPrm:\t0000000000000000\n" +
	"CapEff:\t0000000000000000\n" +
	"CapBnd:\t0000000000000000\n" +
	"CapAmb:\t0000000000000000\n" +
	"NoNewPrivs:\t1\n"

func TestCheckWorkerIdentity(t *testing.T) {
	if err := CheckWorkerIdentity(dedicatedStatus, dedicatedUID, dedicatedGID); err != nil {
		t.Fatalf("dedicated worker refused: %v", err)
	}

	set := func(key, value string) string { return statusWith(dedicatedStatus, key, value) }

	refused := map[string]string{
		"real UID":        set("Uid", "1000\t61001\t61001\t61001"),
		"effective UID":   set("Uid", "61001\t1000\t61001\t61001"),
		"saved UID":       set("Uid", "61001\t61001\t1000\t61001"),
		"filesystem UID":  set("Uid", "61001\t61001\t61001\t1000"),
		"real GID":        set("Gid", "1000\t61002\t61002\t61002"),
		"effective GID":   set("Gid", "61002\t1000\t61002\t61002"),
		"saved GID":       set("Gid", "61002\t61002\t1000\t61002"),
		"filesystem GID":  set("Gid", "61002\t61002\t61002\t1000"),
		"swapped IDs":     set("Uid", "61002\t61002\t61002\t61002"),
		"short Uid":       set("Uid", "61001\t61001\t61001"),
		"long Gid":        set("Gid", "61002\t61002\t61002\t61002\t61002"),
		"one group":       set("Groups", "61002"),
		"groups":          set("Groups", "27 61002"),
		"no Groups":       statusWithout(dedicatedStatus, "Groups"),
		"repeated Groups": dedicatedStatus + "Groups:\t\n",
		"root":            set("Uid", "0\t0\t0\t0"),
		"inheritable":     set("CapInh", "0000000000001000"),
		"permitted":       set("CapPrm", "0000000000001000"),
		"effective":       set("CapEff", "0000000000001000"),
		"bounding":        set("CapBnd", "000001ffffffffff"),
		"ambient":         set("CapAmb", "0000000000001000"),
		"new privileges":  set("NoNewPrivs", "0"),
		"no NoNewPrivs":   statusWithout(dedicatedStatus, "NoNewPrivs"),
		"garbage Uid":     set("Uid", "x\t61001\t61001\t61001"),
		"overflowing Uid": set("Uid", "4294967297\t61001\t61001\t61001"),
		"empty":           "",
	}

	for name, status := range refused {
		if err := CheckWorkerIdentity(status, dedicatedUID, dedicatedGID); !errors.Is(err, ErrPrivileged) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}

	for name, ids := range map[string][2]uint32{
		"root UID":  {0, dedicatedGID},
		"root GID":  {dedicatedUID, 0},
		"unset UID": {unsetID, dedicatedGID},
		"unset GID": {dedicatedUID, unsetID},
		"other UID": {dedicatedUID + 1, dedicatedGID},
		"other GID": {dedicatedUID, dedicatedGID + 1},
	} {
		if err := CheckWorkerIdentity(dedicatedStatus, ids[0], ids[1]); !errors.Is(err, ErrPrivileged) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
}
