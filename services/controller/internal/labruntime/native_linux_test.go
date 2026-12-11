//go:build linux

package labruntime

import (
	"context"
	"slices"
	"testing"
)

func TestNativeHelperctlGetsAFixedEnvironment(t *testing.T) {
	setControllerSecrets(t)

	cmd, err := nativeLauncher{path: HelperctlPath}.command(context.Background(), "helper-info")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cmd.Env, nativeEnv) {
		t.Fatalf("native helperctl environment: %q", cmd.Env)
	}
}
