//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
	"github.com/VanChung369/egresslab/services/network-agent/internal/helperipc"
)

// A bound on the context only: a backend step that ignores cancellation can still overrun it.
const activationPreflightTimeout = 30 * time.Second

const (
	expectedRuntimeIDFlag   = "expected-runtime-id"
	expectedFingerprintFlag = "expected-public-key-sha256"
)

var activationFingerprint = regexp.MustCompile(`^[0-9a-f]{64}$`)

type activationExpectation struct {
	RuntimeID   string
	Fingerprint string
}

// activationFlag refuses an empty value, as from an unset variable, which would start the helper
// without its activation checks; a later value given for the same flag does not hide it.
type activationFlag string

func (f *activationFlag) String() string { return string(*f) }

func (f *activationFlag) Set(value string) error {
	if value == "" {
		return errors.New("must not be empty")
	}
	*f = activationFlag(value)

	return nil
}

func (e activationExpectation) enabled() bool {
	return e.RuntimeID != "" || e.Fingerprint != ""
}

func (e activationExpectation) validate() error {
	if !e.enabled() {
		return nil
	}

	if !helperipc.ValidRuntimeID(e.RuntimeID) {
		return errors.New("invalid expected runtime ID")
	}

	if !activationFingerprint.MatchString(e.Fingerprint) {
		return errors.New("invalid expected public key fingerprint")
	}

	return nil
}

func (e activationExpectation) check(runtimeID, fingerprint string) error {
	if err := e.validate(); err != nil {
		return err
	}

	if !e.enabled() {
		return nil
	}

	if runtimeID != e.RuntimeID {
		return errors.New("activation runtime identity mismatch")
	}

	if fingerprint != e.Fingerprint {
		return errors.New("activation controller fingerprint mismatch")
	}

	return nil
}

type activationSetup struct {
	lifecycle, vault, tunnel, multiProbe, proxy bool
}

// checkActivation runs before the vault, the epoch witness or the socket.
func checkActivation(e activationExpectation, verifier *helperauth.Verifier, setup activationSetup,
	runtimeID string, runtimeErr error) error {
	if !e.enabled() {
		return nil
	}

	if verifier == nil {
		return errors.New("managed activation requires authorization")
	}

	if !setup.lifecycle || !setup.vault || !setup.tunnel || !setup.multiProbe || !setup.proxy {
		return errors.New("managed activation requires full runtime setup")
	}

	if runtimeErr != nil {
		return fmt.Errorf("activation runtime identity: %w", runtimeErr)
	}

	_, fingerprint := verifier.Identity()

	return e.check(runtimeID, fingerprint)
}

type preflighter interface {
	Preflight(ctx context.Context) error
}

func activationPreflight(e activationExpectation, backend preflighter, timeout time.Duration) error {
	if !e.enabled() {
		return nil
	}

	if backend == nil {
		return errors.New("managed activation requires the managed tunnel backend")
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if err := backend.Preflight(ctx); err != nil {
		return fmt.Errorf("managed activation preflight: %w", err)
	}

	return nil
}
