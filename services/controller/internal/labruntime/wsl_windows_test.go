//go:build windows

package labruntime

import (
	"context"
	"slices"
	"testing"
)

func TestWSLCommandsDropControllerSecrets(t *testing.T) {
	setControllerSecrets(t)
	wsl := `C:\Windows\System32\wsl.exe`

	cmd, err := wslLauncher{wsl: wsl}.command(context.Background(), "helper-info")
	if err != nil {
		t.Fatal(err)
	}
	requireNoControllerSecrets(t, "wsl.exe helperctl", cmd)

	list := wslListCommand(context.Background(), wsl, "--list", "--verbose")
	requireNoControllerSecrets(t, "wsl.exe list", list)
	if !slices.Contains(list.Env, "WSL_UTF8=1") {
		t.Fatal("wsl.exe list lost WSL_UTF8")
	}
}
