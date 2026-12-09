//go:build linux

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"flag"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const (
	activationRuntime = "runtime_0123456789abcdef0123456789abcdef"
	otherRuntime      = "runtime_ffffffffffffffffffffffffffffffff"
)

func activationVerifier(t *testing.T) (*helperauth.Verifier, string) {
	t.Helper()

	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	helperID, err := helperauth.NewHelperID()
	if err != nil {
		t.Fatal(err)
	}

	verifier, err := helperauth.NewVerifier(public, helperID)
	if err != nil {
		t.Fatal(err)
	}

	_, fingerprint := verifier.Identity()

	return verifier, fingerprint
}

var fullActivationSetup = activationSetup{lifecycle: true, vault: true, tunnel: true, multiProbe: true, proxy: true}

func TestActivationExpectation(t *testing.T) {
	fingerprint := strings.Repeat("a", 64)
	match := activationExpectation{RuntimeID: activationRuntime, Fingerprint: fingerprint}

	for _, tt := range []struct {
		name                   string
		expect                 activationExpectation
		runtimeID, fingerprint string
		want                   string
	}{
		{"matching", match, activationRuntime, fingerprint, ""},
		{"wrong runtime", match, otherRuntime, fingerprint, "runtime identity mismatch"},
		{"wrong key", match, activationRuntime, strings.Repeat("b", 64), "fingerprint mismatch"},
		{"no runtime", match, "", fingerprint, "runtime identity mismatch"},
		{"no helper key", match, activationRuntime, "", "fingerprint mismatch"},
		{"missing fingerprint", activationExpectation{RuntimeID: activationRuntime}, activationRuntime, fingerprint,
			"invalid expected public key fingerprint"},
		{"missing runtime", activationExpectation{Fingerprint: fingerprint}, activationRuntime, fingerprint,
			"invalid expected runtime ID"},
		{"invalid runtime", activationExpectation{RuntimeID: "runtime_0123", Fingerprint: fingerprint},
			"runtime_0123", fingerprint, "invalid expected runtime ID"},
		{"uppercase fingerprint", activationExpectation{RuntimeID: activationRuntime,
			Fingerprint: strings.Repeat("A", 64)}, activationRuntime, strings.Repeat("A", 64),
			"invalid expected public key fingerprint"},
		{"short fingerprint", activationExpectation{RuntimeID: activationRuntime, Fingerprint: "ab"},
			activationRuntime, "ab", "invalid expected public key fingerprint"},
		{"legacy", activationExpectation{}, "", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.expect.check(tt.runtimeID, tt.fingerprint)
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}

				return
			}

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want %q", err, tt.want)
			}
		})
	}

	if (activationExpectation{}).enabled() || !(activationExpectation{Fingerprint: fingerprint}).enabled() {
		t.Fatal("enabled")
	}
}

func TestEmptyActivationFlagsAreRefused(t *testing.T) {
	runtime := "-" + expectedRuntimeIDFlag + "=" + activationRuntime
	fingerprint := "-" + expectedFingerprintFlag + "=" + strings.Repeat("a", 64)

	for _, tt := range []struct {
		args    []string
		refused bool
	}{
		{nil, false},
		{[]string{runtime, fingerprint}, false},
		{[]string{"-" + expectedRuntimeIDFlag + "=", fingerprint}, true},
		{[]string{runtime, "-" + expectedFingerprintFlag, ""}, true},
		{[]string{"-" + expectedRuntimeIDFlag + "=", runtime, fingerprint}, true},
		{[]string{runtime, "--" + expectedFingerprintFlag + "="}, true},
	} {
		var id, key activationFlag
		set := flag.NewFlagSet("helper", flag.ContinueOnError)
		set.SetOutput(io.Discard)
		set.Var(&id, expectedRuntimeIDFlag, "")
		set.Var(&key, expectedFingerprintFlag, "")
		if err := set.Parse(tt.args); (err != nil) != tt.refused {
			t.Fatalf("%q: %v", tt.args, err)
		}
	}
}

func TestCheckActivation(t *testing.T) {
	verifier, fingerprint := activationVerifier(t)
	expect := activationExpectation{RuntimeID: activationRuntime, Fingerprint: fingerprint}

	if err := checkActivation(expect, verifier, fullActivationSetup, activationRuntime, nil); err != nil {
		t.Fatal(err)
	}

	if err := checkActivation(activationExpectation{}, nil, activationSetup{}, "", errors.New("no machine-id")); err != nil {
		t.Fatalf("legacy start refused: %v", err)
	}

	if err := checkActivation(expect, nil, fullActivationSetup, activationRuntime, nil); err == nil ||
		!strings.Contains(err.Error(), "requires authorization") {
		t.Fatalf("no verifier: %v", err)
	}

	for _, setup := range []activationSetup{
		{vault: true, tunnel: true, multiProbe: true, proxy: true},
		{lifecycle: true, tunnel: true, multiProbe: true, proxy: true},
		{lifecycle: true, vault: true, multiProbe: true, proxy: true},
		{lifecycle: true, vault: true, tunnel: true, proxy: true},
		{lifecycle: true, vault: true, tunnel: true, multiProbe: true},
	} {
		if err := checkActivation(expect, verifier, setup, activationRuntime, nil); err == nil ||
			!strings.Contains(err.Error(), "full runtime setup") {
			t.Fatalf("partial setup %+v: %v", setup, err)
		}
	}

	if err := checkActivation(expect, verifier, fullActivationSetup, "", errors.New("no machine-id")); err == nil ||
		!strings.Contains(err.Error(), "activation runtime identity: no machine-id") {
		t.Fatalf("unreadable runtime ID: %v", err)
	}

	if err := checkActivation(expect, verifier, fullActivationSetup, otherRuntime, nil); err == nil ||
		!strings.Contains(err.Error(), "runtime identity mismatch") {
		t.Fatalf("wrong runtime: %v", err)
	}

	other, _ := activationVerifier(t)
	if err := checkActivation(expect, other, fullActivationSetup, activationRuntime, nil); err == nil ||
		!strings.Contains(err.Error(), "fingerprint mismatch") {
		t.Fatalf("other controller key: %v", err)
	}
}

type preflightFunc func(context.Context) error

func (f preflightFunc) Preflight(ctx context.Context) error { return f(ctx) }

func TestActivationPreflight(t *testing.T) {
	expect := activationExpectation{RuntimeID: activationRuntime, Fingerprint: strings.Repeat("a", 64)}
	calls := 0
	var remaining time.Duration

	ok := preflightFunc(func(ctx context.Context) error {
		calls++
		if deadline, set := ctx.Deadline(); set {
			remaining = time.Until(deadline)
		}
		return nil
	})

	if err := activationPreflight(expect, ok, activationPreflightTimeout); err != nil || calls != 1 {
		t.Fatalf("preflight: %v calls %d", err, calls)
	}

	if remaining <= 0 || remaining > activationPreflightTimeout {
		t.Fatalf("preflight bound %v", remaining)
	}

	if err := activationPreflight(activationExpectation{}, ok, activationPreflightTimeout); err != nil || calls != 1 {
		t.Fatalf("legacy start ran the strict preflight: %v calls %d", err, calls)
	}

	if err := activationPreflight(expect, nil, activationPreflightTimeout); err == nil ||
		!strings.Contains(err.Error(), "managed tunnel backend") {
		t.Fatalf("no managed backend: %v", err)
	}

	failure := errors.New("kernel refused")
	err := activationPreflight(expect, preflightFunc(func(context.Context) error { return failure }),
		activationPreflightTimeout)
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "managed activation preflight") {
		t.Fatalf("failed preflight: %v", err)
	}

	err = activationPreflight(expect, preflightFunc(func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}), 10*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stalled preflight: %v", err)
	}
}
