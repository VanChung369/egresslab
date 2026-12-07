// Package labops never approves on the user's behalf: each caller decides what counts as approval.
package labops

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type Deps struct {
	OpenKeys func(dataDir string) (keystore.KeyStore, error)
	Now      func() time.Time

	// ReservationRoot names the per-user reservation authority; nil means it is unavailable.
	ReservationRoot func() (string, error)

	// DoHRoots, set only by tests, replaces the DNS resolver's built-in roots for dns.google.
	DoHRoots *x509.CertPool
}

const (
	// DefaultBindingWait: how long create-lab, unbind-profile and verify-lab wait for another holder
	// of the profile's binding lock before LAB_BUSY.
	DefaultBindingWait = 2 * time.Second

	// DefaultLongBindingWait: delete-lab and an automatic recovery wait through another holder's
	// helper call (up to 130 s): cleanup is not refused for it, and a recovery does not spend an attempt.
	DefaultLongBindingWait = 150 * time.Second
)

type Session struct {
	Deps

	DataDir  string
	Provider labruntime.RuntimeProvider
	Ctx      context.Context

	// ExpectHelper is set during a recovery: the helper epoch that prepared the faulted hold.
	ExpectHelper string
	// The controlled route rebuild also pins the runtime and key across each step.
	expectRouteRuntime string
	expectRouteKey     string

	// Zero means the defaults.
	BindingWait     time.Duration
	LongBindingWait time.Duration
	LeaseBusyWait   time.Duration
	LeaseBusyGap    time.Duration
}

func (s *Session) bindingWait() time.Duration {
	if s.BindingWait > 0 {
		return s.BindingWait
	}

	return DefaultBindingWait
}

func (s *Session) longBindingWait() time.Duration {
	if s.LongBindingWait > 0 {
		return s.LongBindingWait
	}

	return DefaultLongBindingWait
}

var errProfileUnbound = labruntime.Errorf(labruntime.CodeOwnershipMismatch,
	"the profile is no longer bound to this runtime (an untrust-runtime and a new trust meanwhile)")

// RequireSigningRuntime: the controller signs only for the helper whose identity and public key
// were pinned at trust-runtime.
func RequireSigningRuntime(rt control.TrustedRuntime, info control.LabHelperInfo) error {
	if !info.Valid() ||
		!info.AuthorizationConfigured ||
		info.RuntimeID != rt.ID ||
		info.PublicKeySHA256 != rt.PublicKeySHA256 {
		return labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper's public key is not the one pinned at trust-runtime; after replacing the controller key, run -approve trust-runtime again")
	}

	return nil
}

func sameBinding(a, b control.RuntimeBinding) bool {
	return a.ProfileID == b.ProfileID && a.RuntimeID == b.RuntimeID && a.Namespace == b.Namespace &&
		a.HelperEpoch == b.HelperEpoch && a.UpdatedAt.Equal(b.UpdatedAt)
}

// requireBoundRuntime: inside an update, the runtime must still be trusted as rt and the profile
// bound to nothing else, so that an untrust-runtime or a rebind meanwhile wins over this process.
func requireBoundRuntime(state *control.RuntimeState, kind, target string, rt control.TrustedRuntime, profileID string) error {
	current, ok := state.RuntimeFor(kind, target)
	if !ok || current.ID != rt.ID {
		return labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "the runtime is no longer trusted")
	}

	if binding, bound := state.Binding(profileID); bound && binding.RuntimeID != rt.ID {
		return labruntime.Errorf(labruntime.CodeOwnershipMismatch,
			fmt.Sprintf("profile is bound to runtime %s", binding.RuntimeID))
	}

	return nil
}

// CurrentRuntime checks that the runtime reached now is the trusted one for this provider target.
func (s *Session) CurrentRuntime(state *control.RuntimeState) (control.TrustedRuntime, control.LabHelperInfo, error) {
	rt, ok := state.RuntimeFor(s.Provider.Kind(), s.Provider.Target())
	if !ok {
		hint := "run trust-runtime first"
		if s.Provider.Kind() == "wsl" && s.Provider.Target() == "" {
			hint = "name the distribution with -wsl-distro"
		}

		return control.TrustedRuntime{}, control.LabHelperInfo{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			fmt.Sprintf("%s is not a trusted runtime; %s", s.Provider.Name(), hint))
	}

	info, err := s.Provider.Transport().HelperInfo(s.Ctx)
	if err != nil {
		return control.TrustedRuntime{}, control.LabHelperInfo{}, err
	}

	if info.RuntimeID != rt.ID {
		return control.TrustedRuntime{}, control.LabHelperInfo{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			fmt.Sprintf("%s reports runtime %q, but %s is trusted there", s.Provider.Name(), info.RuntimeID, rt.ID))
	}

	// Every capability is minted for this HelperID, and the helper refuses any other, so a recovery
	// can never act on a helper restarted after its preflight.
	if s.ExpectHelper != "" && info.HelperID != s.ExpectHelper {
		return control.TrustedRuntime{}, control.LabHelperInfo{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper changed during the recovery")
	}
	if s.expectRouteRuntime != "" && (rt.ID != s.expectRouteRuntime ||
		rt.PublicKeySHA256 != s.expectRouteKey || info.PublicKeySHA256 != s.expectRouteKey ||
		info.Interface < control.LabRouteProbeInterface) {
		return control.TrustedRuntime{}, control.LabHelperInfo{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the approved route recovery runtime changed")
	}

	return rt, info, nil
}

// LockBinding holds profileID's binding lock; another holder of the same profile keeps it from
// this one for up to wait, or until ctx ends, and then the answer is LAB_BUSY.
func (s *Session) LockBinding(ctx context.Context, profileID string, wait time.Duration) (func(), error) {
	file, err := control.LockProfileBinding(ctx, s.DataDir, profileID, wait)
	if errors.Is(err, control.ErrProfileBindingBusy) {
		return nil, labruntime.Errorf(labruntime.CodeLabBusy, err.Error())
	}

	if err != nil {
		return nil, err
	}

	return func() { _ = file.Close() }, nil
}

func LoadProfile(dataDir, id string) (control.RoutingProfile, error) {
	store, err := control.NewStore(filepath.Join(dataDir, "state.json"))
	if err != nil {
		return control.RoutingProfile{}, err
	}

	for _, profile := range store.Profiles() {
		if profile.ID == id {
			return profile, nil
		}
	}

	return control.RoutingProfile{}, errors.New("profile not found in controller state")
}

// DefaultReservationRoot is independent of EGRESSLAB_DATA_DIR and of the runtime: another data
// directory must not select another authority.
func DefaultReservationRoot() (string, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}

	if !filepath.IsAbs(config) {
		return "", errors.New("configuration directory must be absolute")
	}

	return filepath.Join(config, "EgressLab"), nil
}
