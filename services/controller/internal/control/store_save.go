package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// ErrUnsynced: the state file was replaced, so the change is visible, but its directory sync failed
// and a crash could still lose it.
var ErrUnsynced = errors.New("state saved but not confirmed on disk")

// routedStateVersion marks a state with a profile whose route is not the default. Without one the
// state stays version 1, byte for byte, and a controller from before routes still reads it; with one,
// such a controller refuses the version rather than drop the route.
const routedStateVersion = 2

func stateVersion(profiles []RoutingProfile) int {
	for _, p := range profiles {
		if p.Route != (RouteDefinition{}) {
			return routedStateVersion
		}
	}

	return 1
}

// Replaced by tests.
var (
	replaceState = replaceStateFile
	syncStateDir = syncDir
)

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}

	contents, err := json.MarshalIndent(snapshot{Version: stateVersion(s.profiles), Profiles: s.profiles, Endpoints: s.proxies}, "", "  ")
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".egresslab-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	err = tmp.Chmod(0600)
	if err == nil {
		_, err = tmp.Write(contents)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}

	if err = replaceState(tmp.Name(), s.path); err != nil {
		return err
	}

	if err = syncStateDir(filepath.Dir(s.path)); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsynced, err)
	}

	return nil
}

// syncDir makes a rename in dir survive a crash. Windows has no directory fsync, and a filesystem
// that cannot sync a directory is left as it is.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}

	d, err := os.Open(dir)
	if err != nil {
		return err
	}

	err = d.Sync()
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		err = nil
	}

	return errors.Join(err, d.Close())
}
