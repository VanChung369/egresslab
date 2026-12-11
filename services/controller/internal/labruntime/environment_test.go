package labruntime

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/secretenv"
)

func setControllerSecrets(t *testing.T) {
	t.Helper()
	t.Setenv(secretenv.AgentToken, "agent-secret")
	t.Setenv(secretenv.ControlToken, "control-secret")
}

func requireNoControllerSecrets(t *testing.T, name string, cmd *exec.Cmd) {
	t.Helper()
	if cmd.Env == nil {
		t.Fatalf("%s inherits the controller's environment", name)
	}
	for _, entry := range cmd.Env {
		for _, secret := range []string{secretenv.AgentToken, secretenv.ControlToken} {
			if strings.HasPrefix(strings.ToUpper(entry), secret+"=") {
				t.Fatalf("%s receives %s", name, secret)
			}
		}
	}
}

func TestLimaCommandsDropControllerSecrets(t *testing.T) {
	setControllerSecrets(t)
	requireNoControllerSecrets(t, "limactl", limaCommand(context.Background(), "/opt/homebrew/bin/limactl", "list"))

	cmd, err := limaLauncher{instance: defaultLimaInstance}.command(context.Background(), "helper-info")
	if err != nil {
		t.Skipf("no trusted limactl here: %v", err)
	}
	requireNoControllerSecrets(t, "lima launcher", cmd)
}

type inheritingLauncher struct{ fakeLauncher }

func (f *inheritingLauncher) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	cmd, err := f.fakeLauncher.command(ctx, args...)
	if cmd != nil {
		cmd.Env = nil
	}
	return cmd, err
}

func TestHelperctlNeverInheritsTheControllerEnvironment(t *testing.T) {
	transport := &commandTransport{l: &inheritingLauncher{fakeLauncher{mode: "ok"}}}

	if _, err := transport.run(context.Background(), labAuthorizeCheckOp, nil, "authorize-provisioning"); !errors.Is(err, errInheritedEnvironment) {
		t.Fatalf("helperctl ran with the inherited environment: %v", err)
	}
	if _, err := transport.OpenProxyStream(context.Background(), proxyCapability()); !errors.Is(err, errInheritedEnvironment) {
		t.Fatalf("proxy-stream ran with the inherited environment: %v", err)
	}
}
