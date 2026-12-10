package main

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A slow client can hold a connection open in no phase of a request.
func TestNewServerBoundsEveryPhase(t *testing.T) {
	server := newServer(http.NotFoundHandler())

	if server.ReadHeaderTimeout <= 0 || server.ReadTimeout <= 0 || server.WriteTimeout <= 0 || server.IdleTimeout <= 0 {
		t.Fatalf("unbounded server: header %s, read %s, write %s, idle %s",
			server.ReadHeaderTimeout, server.ReadTimeout, server.WriteTimeout, server.IdleTimeout)
	}
}

func TestIncompleteUninstallRefusesAgent(t *testing.T) {
	state := t.TempDir()
	marker := filepath.Join(state, "uninstall.pending")
	if err := requireNoUninstall(marker); err != nil {
		t.Fatalf("no marker: %v", err)
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := requireNoUninstall(marker); err == nil || !strings.Contains(err.Error(), "resume uninstall") {
		t.Fatalf("marker did not block startup: %v", err)
	}
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		return
	}
	if err := os.Chmod(state, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(state, 0o700) })
	if err := requireNoUninstall(marker); err != nil {
		t.Fatalf("a state directory private to root blocked the agent: %v", err)
	}
}
