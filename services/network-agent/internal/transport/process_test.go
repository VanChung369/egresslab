package transport

import (
	"errors"
	"strings"
	"testing"
)

const testBootID = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"

func testStat(comm, state, start string) string {
	fields := make([]string, statStartTimeField+3)
	for i := range fields {
		fields[i] = "0"
	}
	fields[statStateField] = state
	fields[statStartTimeField] = start
	return "4242 (" + comm + ") " + strings.Join(fields, " ") + "\n"
}

func TestParseProcessStat(t *testing.T) {
	for name, tc := range map[string]struct {
		stat  string
		state byte
		start uint64
	}{
		"plain":            {testStat("wstunnel", "S", "123456"), 'S', 123456},
		"zombie":           {testStat("wstunnel", "Z", "7"), 'Z', 7},
		"spaces in name":   {testStat("a b ) c", "R", "99"), 'R', 99},
		"parens in name":   {testStat("(x)) (", "S", "5"), 'S', 5},
		"large start time": {testStat("x", "S", "18446744073709551615"), 'S', 18446744073709551615},
	} {
		state, start, err := parseProcessStat(tc.stat)
		if err != nil || state != tc.state || start != tc.start {
			t.Errorf("%s: got %c %d %v", name, state, start, err)
		}
	}

	for name, stat := range map[string]string{
		"empty":          "",
		"no name":        "4242 S 1 2 3",
		"short":          "4242 (x) S 1 2 3",
		"long state":     testStat("x", "SS", "1"),
		"signed start":   testStat("x", "S", "-1"),
		"garbage start":  testStat("x", "S", "1e3"),
		"overflow start": testStat("x", "S", "18446744073709551616"),
	} {
		if _, _, err := parseProcessStat(stat); !errors.Is(err, ErrProcessIdentity) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
}

func TestParseBootID(t *testing.T) {
	if id, err := parseBootID(testBootID + "\n"); err != nil || id != testBootID {
		t.Fatalf("got %q %v", id, err)
	}
	for _, raw := range []string{"", "x", strings.ToUpper(testBootID), testBootID + "0", strings.ReplaceAll(testBootID, "-", "")} {
		if _, err := parseBootID(raw); !errors.Is(err, ErrProcessIdentity) {
			t.Errorf("%q accepted (%v)", raw, err)
		}
	}
}

func TestProcessRecordValidity(t *testing.T) {
	valid := ProcessRecord{
		Owner:      testOwner(),
		Process:    ProcessIdentity{BootID: testBootID, PID: 4242, StartTime: 123456},
		Executable: FileIdentity{Device: 1, Inode: 2},
	}
	if !valid.valid() {
		t.Fatal("valid record refused")
	}

	for name, mutate := range map[string]func(*ProcessRecord){
		"no owner":      func(r *ProcessRecord) { r.Owner = Owner{} },
		"invalid owner": func(r *ProcessRecord) { r.Owner.Generation = "x" },
		"no boot ID":    func(r *ProcessRecord) { r.Process.BootID = "" },
		"bad boot ID":   func(r *ProcessRecord) { r.Process.BootID = "not-a-boot-id" },
		"zero PID":      func(r *ProcessRecord) { r.Process.PID = 0 },
		"negative PID":  func(r *ProcessRecord) { r.Process.PID = -1 },
		"no executable": func(r *ProcessRecord) { r.Executable = FileIdentity{} },
	} {
		record := valid
		mutate(&record)
		if record.valid() {
			t.Errorf("%s: accepted", name)
		}
	}
}
