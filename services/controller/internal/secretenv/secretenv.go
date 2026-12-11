package secretenv

import (
	"os"
	"strings"
)

const (
	AgentToken   = "EGRESSLAB_AGENT_TOKEN"
	ControlToken = "EGRESSLAB_CONTROL_TOKEN"
)

var names = []string{AgentToken, ControlToken}

func Inherited() []string {
	return Without(os.Environ())
}

func Without(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if !secret(entry) {
			out = append(out, entry)
		}
	}
	return out
}

func SafeForChild(env []string) bool {
	if env == nil {
		return false
	}
	for _, entry := range env {
		if secret(entry) {
			return false
		}
	}
	return true
}

func secret(entry string) bool {
	for _, name := range names {
		if len(entry) >= len(name) && strings.EqualFold(entry[:len(name)], name) &&
			(len(entry) == len(name) || entry[len(name)] == '=') {
			return true
		}
	}
	return false
}
