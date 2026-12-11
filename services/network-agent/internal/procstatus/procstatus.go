// Package procstatus checks a Linux process's privileges from its /proc/self/status. It imports
// little: a worker started for every connection links it.
package procstatus

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// ErrPrivileged refuses the agent or a worker that holds privileges (docs/PRIVILEGED-HELPER.md).
var ErrPrivileged = errors.New("the network agent must run as an unprivileged user")

const idFields = 4 // real, effective, saved and filesystem

const unsetID = ^uint32(0)

var (
	agentEmptySets  = []string{"CapPrm", "CapEff", "CapAmb"}
	workerEmptySets = []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"}
)

// CheckAgent requires every UID and GID non-zero and no permitted, effective or ambient capability.
func CheckAgent(status string) error {
	return checkUnprivileged(status, agentEmptySets...)
}

// CheckDroppedWorker is a helper worker's self-check after setpriv: the agent's requirements, no
// inheritable or bounding capabilities either, and no_new_privs.
func CheckDroppedWorker(status string) error {
	if err := checkUnprivileged(status, workerEmptySets...); err != nil {
		return err
	}

	fields, err := statusFields(status, "NoNewPrivs")
	if err != nil {
		return err
	}

	if fields["NoNewPrivs"] != "1" {
		return fmt.Errorf("%w: no_new_privs is not set", ErrPrivileged)
	}

	return nil
}

func CheckWorkerIdentity(status string, uid, gid uint32) error {
	if uid == 0 || gid == 0 || uid == unsetID || gid == unsetID {
		return fmt.Errorf("%w: no dedicated identity", ErrPrivileged)
	}

	if err := CheckDroppedWorker(status); err != nil {
		return err
	}

	fields, err := statusFields(status, "Uid", "Gid", "Groups")
	if err != nil {
		return err
	}

	for _, expected := range []struct {
		key  string
		want uint32
	}{{"Uid", uid}, {"Gid", gid}} {
		ids := strings.Fields(fields[expected.key])
		if len(ids) != idFields {
			return fmt.Errorf("%w: cannot parse %s", ErrPrivileged, expected.key)
		}

		for _, raw := range ids {
			id, err := strconv.ParseUint(raw, 10, 32)
			if err != nil || uint32(id) != expected.want {
				return fmt.Errorf("%w: %s is not the dedicated identity", ErrPrivileged, expected.key)
			}
		}
	}

	if fields["Groups"] != "" {
		return fmt.Errorf("%w: holds supplementary groups", ErrPrivileged)
	}

	return nil
}

func checkUnprivileged(status string, emptySets ...string) error {
	fields, err := statusFields(status, append([]string{"Uid", "Gid"}, emptySets...)...)
	if err != nil {
		return err
	}

	for _, key := range []string{"Uid", "Gid"} {
		if err := checkIDs(key, fields[key]); err != nil {
			return err
		}
	}

	for _, set := range emptySets {
		mask, err := strconv.ParseUint(fields[set], 16, 64)
		if err != nil {
			return fmt.Errorf("%w: cannot parse %s", ErrPrivileged, set)
		}

		if mask != 0 {
			return fmt.Errorf("%w: holds capabilities (%s %s)", ErrPrivileged, set, fields[set])
		}
	}

	return nil
}

func checkIDs(key, value string) error {
	ids := strings.Fields(value)
	if len(ids) != idFields {
		return fmt.Errorf("%w: cannot parse %s", ErrPrivileged, key)
	}

	for _, id := range ids {
		parsed, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return fmt.Errorf("%w: cannot parse %s", ErrPrivileged, key)
		}

		if parsed == 0 {
			return fmt.Errorf("%w: running with %s 0 (start it as your normal user, without sudo)",
				ErrPrivileged, key)
		}
	}

	return nil
}

// statusFields reads keys from the status, each exactly once.
func statusFields(status string, keys ...string) (map[string]string, error) {
	fields := make(map[string]string, len(keys))

	for _, line := range strings.Split(status, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok || !slices.Contains(keys, key) {
			continue
		}

		if _, repeated := fields[key]; repeated {
			return nil, fmt.Errorf("%w: repeated %s", ErrPrivileged, key)
		}

		fields[key] = strings.TrimSpace(value)
	}

	for _, key := range keys {
		if _, found := fields[key]; !found {
			return nil, fmt.Errorf("%w: no %s in the process status", ErrPrivileged, key)
		}
	}

	return fields, nil
}
