package labruntime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"
)

type Target struct {
	Name    string `json:"name"`
	Running bool   `json:"running"`
	Helper  bool   `json:"helper"` // a helper answered on the running target; the lister leaves it false
}

func ListTargets(ctx context.Context, kind string) ([]Target, error) {
	switch kind {
	case "lima":
		return listLima(ctx)
	case "wsl":
		return listWSL(ctx)
	case "native":
		return []Target{}, nil
	default:
		return nil, fmt.Errorf("no targets to list for runtime %q", kind)
	}
}

// parseLimaList reads `limactl list --format '{{.Name}} {{.Status}}'`.
func parseLimaList(out []byte) []Target {
	targets := []Target{}

	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) != 2 || !instancePattern.MatchString(fields[0]) {
			continue
		}

		targets = append(targets, Target{Name: fields[0], Running: fields[1] == "Running"})
	}

	return targets
}

// parseWSLNames reads `wsl.exe --list --quiet`, which prints UTF-16LE unless WSL_UTF8 is honoured.
func parseWSLNames(out []byte) []string {
	text := string(out)

	if bytes.IndexByte(out, 0) >= 0 {
		units := make([]uint16, 0, len(out)/2)
		for i := 0; i+1 < len(out); i += 2 {
			units = append(units, uint16(out[i])|uint16(out[i+1])<<8)
		}

		text = string(utf16.Decode(units))
	}

	names := []string{}

	for line := range strings.Lines(strings.TrimPrefix(text, "\uFEFF")) {
		name := strings.TrimSpace(line)
		if instancePattern.MatchString(name) {
			names = append(names, name)
		}
	}

	return names
}

var errWSLExit = errors.New("wsl.exe exited with an error")

func wslList(run func(args ...string) ([]byte, error)) ([]Target, error) {
	all, err := run("--list", "--quiet")
	if err != nil {
		return nil, err
	}

	running, err := run("--list", "--running", "--quiet")
	if errors.Is(err, errWSLExit) {
		running = nil
	} else if err != nil {
		return nil, err
	}

	return wslTargets(parseWSLNames(all), parseWSLNames(running)), nil
}

func wslTargets(all, running []string) []Target {
	targets := make([]Target, 0, len(all))

	for _, name := range all {
		targets = append(targets, Target{Name: name, Running: containsName(running, name)})
	}

	return targets
}

func containsName(names []string, name string) bool {
	for _, n := range names {
		if strings.EqualFold(n, name) {
			return true
		}
	}

	return false
}
