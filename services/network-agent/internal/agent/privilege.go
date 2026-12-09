package agent

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// The HTTP-facing agent must never hold the privileges that ip/wg/nft changes need
// (docs/PRIVILEGED-HELPER.md).
var ErrPrivilegedAgent = errors.New("the network agent must run as an unprivileged user")

const procStatusIDFields = 4 // real, effective, saved and filesystem

var (
	agentEmptyCapabilitySets  = []string{"CapPrm", "CapEff", "CapAmb"}
	workerEmptyCapabilitySets = []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"}
)

// RequireUnprivilegedAgent fails closed if the process status cannot be read on Linux.
func RequireUnprivilegedAgent() error {
	if runtime.GOOS != "linux" {
		return nil
	}

	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return fmt.Errorf("%w: cannot read process status: %v", ErrPrivilegedAgent, err)
	}

	return checkAgentPrivileges(string(status))
}

func checkAgentPrivileges(procStatus string) error {
	return checkUnprivilegedStatus(procStatus, agentEmptyCapabilitySets...)
}

// CheckDroppedWorkerStatus is a helper worker's self-check after setpriv: the agent's requirements,
// no inheritable or bounding capabilities either, and no_new_privs.
func CheckDroppedWorkerStatus(procStatus string) error {
	if err := checkUnprivilegedStatus(procStatus, workerEmptyCapabilitySets...); err != nil {
		return err
	}

	fields, err := procStatusFields(procStatus, "NoNewPrivs")
	if err != nil {
		return err
	}

	if fields["NoNewPrivs"] != "1" {
		return fmt.Errorf("%w: no_new_privs is not set", ErrPrivilegedAgent)
	}

	return nil
}

// checkUnprivilegedStatus requires every UID and GID non-zero and each named capability set empty.
func checkUnprivilegedStatus(procStatus string, emptySets ...string) error {
	fields, err := procStatusFields(procStatus, append([]string{"Uid", "Gid"}, emptySets...)...)
	if err != nil {
		return err
	}

	for _, key := range []string{"Uid", "Gid"} {
		ids := strings.Fields(fields[key])
		if len(ids) != procStatusIDFields {
			return fmt.Errorf("%w: cannot parse %s", ErrPrivilegedAgent, key)
		}

		for _, id := range ids {
			value, err := strconv.ParseUint(id, 10, 32)
			if err != nil {
				return fmt.Errorf("%w: cannot parse %s", ErrPrivilegedAgent, key)
			}

			if value == 0 {
				return fmt.Errorf("%w: running with %s 0 (start it as your normal user, without sudo)",
					ErrPrivilegedAgent, key)
			}
		}
	}

	for _, set := range emptySets {
		mask, err := strconv.ParseUint(fields[set], 16, 64)
		if err != nil {
			return fmt.Errorf("%w: cannot parse %s", ErrPrivilegedAgent, set)
		}

		if mask != 0 {
			return fmt.Errorf("%w: holds capabilities (%s %s)", ErrPrivilegedAgent, set, fields[set])
		}
	}

	return nil
}

// procStatusFields reads keys from /proc/self/status, each exactly once.
func procStatusFields(procStatus string, keys ...string) (map[string]string, error) {
	fields := make(map[string]string, len(keys))

	for _, line := range strings.Split(procStatus, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok || !slices.Contains(keys, key) {
			continue
		}

		if _, repeated := fields[key]; repeated {
			return nil, fmt.Errorf("%w: repeated %s", ErrPrivilegedAgent, key)
		}

		fields[key] = strings.TrimSpace(value)
	}

	for _, key := range keys {
		if _, found := fields[key]; !found {
			return nil, fmt.Errorf("%w: no %s in the process status", ErrPrivilegedAgent, key)
		}
	}

	return fields, nil
}
