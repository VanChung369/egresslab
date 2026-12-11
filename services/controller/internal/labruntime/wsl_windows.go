//go:build windows

package labruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/secretenv"
)

type wslLauncher struct {
	wsl    string
	distro string
}

func newWSL(distro string) (launcher, error) {
	if distro != "" && !instancePattern.MatchString(distro) {
		return nil, errors.New("invalid WSL distribution name")
	}

	wsl, err := wslPath()
	if err != nil {
		return nil, err
	}

	return wslLauncher{wsl: wsl, distro: distro}, nil
}

func wslPath() (string, error) {
	root := os.Getenv("SystemRoot")
	if !filepath.IsAbs(root) {
		return "", errors.New("invalid Windows SystemRoot")
	}

	return filepath.Join(root, "System32", "wsl.exe"), nil
}

func (wslLauncher) kind() string     { return "wsl" }
func (l wslLauncher) target() string { return l.distro }

func (l wslLauncher) name() string {
	if l.distro == "" {
		return "wsl"
	}

	return "wsl:" + l.distro
}

func (l wslLauncher) detect() error {
	if _, err := os.Stat(l.wsl); err != nil {
		return errors.New("WSL is not installed (wsl.exe not found)")
	}

	return nil
}

func (l wslLauncher) args(args ...string) []string {
	out := []string{}
	if l.distro != "" {
		out = append(out, "--distribution", l.distro)
	}

	// --exec runs the program directly, without a Linux shell.
	return append(append(out, "--exec", HelperctlPath), args...)
}

func (l wslLauncher) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	return wslCommand(ctx, l.wsl, l.args(args...)...), nil
}

func wslCommand(ctx context.Context, wsl string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, wsl, args...)
	cmd.Env = secretenv.Inherited()
	return cmd
}

func wslListCommand(ctx context.Context, wsl string, args ...string) *exec.Cmd {
	cmd := wslCommand(ctx, wsl, args...)
	cmd.Env = append(cmd.Env, "WSL_UTF8=1")
	cmd.WaitDelay = time.Second
	return cmd
}

func listWSL(ctx context.Context) ([]Target, error) {
	wsl, err := wslPath()
	if err != nil {
		return nil, err
	}

	return wslList(func(args ...string) ([]byte, error) {
		cmd := wslListCommand(ctx, wsl, args...)

		out, err := cmd.Output()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return out, fmt.Errorf("%w: %v", errWSLExit, err)
		}

		return out, err
	})
}
