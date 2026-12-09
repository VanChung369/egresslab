//go:build !windows

package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ip's diagnostics never mix into what it prints: a read that reports one is refused with it, a write
// that reports one still succeeds, and a failure keeps it.
func TestIPRunnerKeepsStderrOutOfItsOutput(t *testing.T) {
	ip := filepath.Join(t.TempDir(), "ip")
	script := "#!/bin/sh\necho 'Warning: kernel detail' >&2\n[ \"$1\" = fail ] && exit 1\necho '[]'\n"

	if err := os.WriteFile(ip, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	run := ipRunner(ip)
	ctx := context.Background()

	for _, read := range [][]string{{"-json", "link", "show"}, {"-n", "lab", "-j", "route", "show"}, {"netns", "pids", "lab"}} {
		if output, err := run(ctx, read...); err == nil || !strings.Contains(err.Error(), "Warning: kernel detail") {
			t.Fatalf("%v read %q despite its diagnostic: %v", read, output, err)
		}
	}

	if output, err := run(ctx, "link", "set", "lo", "up"); err != nil || string(output) != "[]\n" {
		t.Fatalf("write output %q: %v", output, err)
	}

	if _, err := run(ctx, "fail"); err == nil || !strings.Contains(err.Error(), "Warning: kernel detail") {
		t.Fatalf("failure without its diagnostic: %v", err)
	}
}
