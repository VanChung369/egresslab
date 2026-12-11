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

type environmentLauncher struct {
	fakeLauncher
	env  []string
	cmds []*exec.Cmd
}

func (f *environmentLauncher) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	cmd, err := f.fakeLauncher.command(ctx, args...)
	if cmd != nil {
		cmd.Env = f.env
		f.cmds = append(f.cmds, cmd)
	}
	return cmd, err
}

func TestHelperctlNeverInheritsTheControllerEnvironment(t *testing.T) {
	tests := []struct {
		name string
		env  []string
	}{
		{"inherited", nil},
		{"agent token", append(secretenv.Inherited(), secretenv.AgentToken+"=agent-secret")},
		{"control token", []string{"LANG=C", strings.ToLower(secretenv.ControlToken) + "=control-secret"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			launcher := &environmentLauncher{fakeLauncher: fakeLauncher{mode: "ok"}, env: tt.env}
			transport := &commandTransport{l: launcher}

			if _, err := transport.run(context.Background(), labAuthorizeCheckOp, nil, "authorize-provisioning"); !errors.Is(err, errUnsafeChildEnvironment) {
				t.Fatalf("helperctl ran with an unsafe environment: %v", err)
			}
			if _, err := transport.OpenProxyStream(context.Background(), proxyCapability()); !errors.Is(err, errUnsafeChildEnvironment) {
				t.Fatalf("proxy-stream ran with an unsafe environment: %v", err)
			}
			if len(launcher.cmds) != 2 {
				t.Fatalf("want 2 commands, got %d", len(launcher.cmds))
			}
			for _, cmd := range launcher.cmds {
				if cmd.Process != nil {
					t.Fatalf("%s started before the refusal", cmd.Args)
				}
			}
		})
	}
}

func TestFakeHelperctlRunsWithControllerSecretsSet(t *testing.T) {
	setControllerSecrets(t)
	transport := &commandTransport{l: &fakeLauncher{mode: "ok"}}
	if _, err := transport.HelperInfo(context.Background()); err != nil {
		t.Fatalf("a launcher that drops the secrets must still run: %v", err)
	}
}
