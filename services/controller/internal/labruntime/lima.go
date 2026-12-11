package labruntime

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/secretenv"
)

const defaultLimaInstance = "egresslab"

// WSL distribution and Lima instance names.
var instancePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

var (
	errLimaMissing   = errors.New("limactl not found in /opt/homebrew/bin or /usr/local/bin: install Lima with Homebrew")
	errLimaUntrusted = errors.New("limactl is not a trusted executable")
)

type limaLauncher struct{ instance string }

func newLima(instance string) (launcher, error) {
	if instance == "" {
		instance = defaultLimaInstance
	}

	if !instancePattern.MatchString(instance) {
		return nil, errors.New("invalid Lima instance name")
	}

	return limaLauncher{instance: instance}, nil
}

func (limaLauncher) kind() string     { return "lima" }
func (l limaLauncher) target() string { return l.instance }
func (l limaLauncher) name() string   { return "lima:" + l.instance }

func (l limaLauncher) detect() error {
	_, err := resolveLimactl()
	return err
}

func (l limaLauncher) args(args ...string) []string {
	return append([]string{"shell", "--workdir", "/", l.instance, HelperctlPath}, args...)
}

func (l limaLauncher) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	limactl, err := resolveLimactl()
	if err != nil {
		return nil, err
	}

	return limaCommand(ctx, limactl, l.args(args...)...), nil
}

func limaCommand(ctx context.Context, limactl string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, limactl, args...)
	cmd.Env = secretenv.Inherited()
	return cmd
}

func listLima(ctx context.Context) ([]Target, error) {
	limactl, err := resolveLimactl()
	if err != nil {
		return nil, err
	}

	cmd := limaCommand(ctx, limactl, "list", "--format", "{{.Name}} {{.Status}}")
	cmd.WaitDelay = time.Second

	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("limactl list: %w", err)
	}

	return parseLimaList(out), nil
}
