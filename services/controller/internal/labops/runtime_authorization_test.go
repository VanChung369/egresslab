package labops

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// unsignedTransport is a helper transport that cannot send a provisioning check.
type unsignedTransport struct{ labruntime.HelperTransport }

type unsignedProvider struct {
	*readinessProvider
}

func (p unsignedProvider) Transport() labruntime.HelperTransport {
	return unsignedTransport{p.transport}
}

func TestVerifyRuntimeAuthorization(t *testing.T) {
	f := newReadinessFixture(t)

	got, err := f.session.VerifyRuntimeAuthorization(readyRuntime, control.LabRouteTrafficInterface)
	if err != nil {
		t.Fatal(err)
	}

	if !got.CapabilityVerified || !got.ReadyForTrust || got.HelperID != readyHelper || got.RuntimeID != readyRuntime ||
		got.Provider != "lima" || got.Target != "egresslab" {
		t.Fatalf("authorization: %+v", got)
	}

	if len(f.transport.checks) != 1 || f.transport.infoCalls != 3 || f.keys.signs != 1 {
		t.Fatalf("%d checks, %d helper info reads, %d signatures", len(f.transport.checks), f.transport.infoCalls, f.keys.signs)
	}

	capability := f.transport.checks[0]
	if capability.Claims.Intent != (control.LabIntent{Operation: control.LabProvisioningCheckOp}) ||
		capability.Claims.HelperID != readyHelper {
		t.Fatalf("signed claims: %+v", capability.Claims)
	}

	raw, err := json.Marshal(capability.Claims)
	if err != nil {
		t.Fatal(err)
	}

	signature, err := base64.RawURLEncoding.DecodeString(capability.Signature)
	if err != nil || !ed25519.Verify(f.keys.public, append([]byte("egresslab/helper-capability/v1\x00"), raw...), signature) {
		t.Fatal("the check is not signed by this controller's key")
	}

	output, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Contains(output, []byte(capability.Signature)) || bytes.Contains(output, []byte(capability.Claims.Nonce)) {
		t.Fatalf("the result carries the capability: %s", output)
	}

	if entries, err := os.ReadDir(f.session.DataDir); err != nil || len(entries) != 0 {
		t.Fatalf("an authorization check wrote to the data directory: %v %v", entries, err)
	}
}

func TestVerifyRuntimeAuthorizationRefusals(t *testing.T) {
	denied := labruntime.Errorf(labruntime.CodeAuthorizationDenied, "authorization denied")
	usage := labruntime.Errorf(labruntime.CodeInvalidRequest, "usage: egresslab-helperctl ping")
	unavailable := labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "helper unreachable")
	storage := errors.New("secure storage refused to sign")

	for _, tt := range []struct {
		name   string
		change func(*readinessFixture)
		code   string
		err    error
		checks int
	}{
		{name: "readiness refused", change: func(f *readinessFixture) {
			f.transport.labs = []control.LabInfo{{ProfileID: "profile_0123456789abcdef"}}
		}, code: labruntime.CodeLabExists},
		{name: "transport without the check", change: func(f *readinessFixture) {
			f.session.Provider = unsignedProvider{f.provider}
		}, err: labruntime.ErrNotImplemented},
		{name: "secure storage cannot sign", change: func(f *readinessFixture) { f.keys.signErr = storage }, err: storage},
		{name: "helper without the check", change: func(f *readinessFixture) { f.transport.checkErr = denied },
			code: labruntime.CodeAuthorizationDenied, checks: 1},
		{name: "helperctl without the command", change: func(f *readinessFixture) { f.transport.checkErr = usage },
			code: labruntime.CodeInvalidRequest, checks: 1},
		{name: "check unavailable", change: func(f *readinessFixture) { f.transport.checkErr = unavailable },
			code: labruntime.CodeRuntimeUnavailable, checks: 1},
		{name: "helper restart during the check", change: func(f *readinessFixture) {
			f.transport.onCheck = func() {
				again := f.info
				again.HelperID = nextHelper
				f.transport.infos = []control.LabHelperInfo{again}
			}
		}, code: labruntime.CodeStateUncertain, checks: 1},
		{name: "helper unreachable after the check", change: func(f *readinessFixture) {
			f.transport.onCheck = func() { f.transport.infoErr = unavailable }
		}, code: labruntime.CodeRuntimeUnavailable, checks: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newReadinessFixture(t)
			tt.change(f)

			got, err := f.session.VerifyRuntimeAuthorization(readyRuntime, control.LabRouteTrafficInterface)
			if got != (RuntimeAuthorization{}) {
				t.Fatalf("refused authorization returned %+v", got)
			}

			switch {
			case tt.err != nil && !errors.Is(err, tt.err):
				t.Fatalf("got %v, want %v", err, tt.err)
			case tt.err == nil && labruntime.ErrorCode(err) != tt.code:
				t.Fatalf("got %v, want %s", err, tt.code)
			}

			if len(f.transport.checks) != tt.checks {
				t.Fatalf("%d checks sent, want %d", len(f.transport.checks), tt.checks)
			}

			if runtimeStateBytes(t, f.session.DataDir) != nil {
				t.Fatal("a refused authorization changed the trusted runtimes")
			}
		})
	}
}

func TestTrustReadyRuntimeRequiresTheSignedCheck(t *testing.T) {
	denied := labruntime.Errorf(labruntime.CodeAuthorizationDenied, "authorization denied")
	unavailable := labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "helper unreachable")

	for _, tt := range []struct {
		name   string
		change func(*readinessFixture)
		code   string
		err    error
	}{
		{name: "helper without the check", change: func(f *readinessFixture) { f.transport.checkErr = denied },
			code: labruntime.CodeAuthorizationDenied},
		{name: "transport without the check", change: func(f *readinessFixture) {
			f.session.Provider = unsignedProvider{f.provider}
		}, err: labruntime.ErrNotImplemented},
		{name: "a lab appears during the check", change: func(f *readinessFixture) {
			f.transport.onCheck = func() { f.transport.labs = []control.LabInfo{{ProfileID: "profile_0123456789abcdef"}} }
		}, code: labruntime.CodeLabExists},
		{name: "inventory unavailable after the check", change: func(f *readinessFixture) {
			f.transport.onCheck = func() { f.transport.labsErr = unavailable }
		}, code: labruntime.CodeRuntimeUnavailable},
		{name: "helper restart before the trust is written", change: func(f *readinessFixture) {
			again := f.info
			again.HelperID = nextHelper
			f.transport.infos = []control.LabHelperInfo{f.info, f.info, f.info, again}
		}, code: labruntime.CodeStateUncertain},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newReadinessFixture(t)
			tt.change(f)

			trusted, err := f.session.TrustReadyRuntime(readyRuntime, control.LabRouteTrafficInterface)
			if trusted != (control.TrustedRuntime{}) {
				t.Fatalf("refused trust returned %+v", trusted)
			}

			switch {
			case tt.err != nil && !errors.Is(err, tt.err):
				t.Fatalf("got %v, want %v", err, tt.err)
			case tt.err == nil && labruntime.ErrorCode(err) != tt.code:
				t.Fatalf("got %v, want %s", err, tt.code)
			}

			if runtimeStateBytes(t, f.session.DataDir) != nil {
				t.Fatal("a refused trust changed the trusted runtimes")
			}
		})
	}
}

func TestUnsignedProviderHidesTheCheck(t *testing.T) {
	f := newReadinessFixture(t)
	if _, ok := (unsignedProvider{f.provider}).Transport().(labruntime.ProvisioningCheckTransport); ok {
		t.Fatal("the unsigned transport exposes the check")
	}

	if _, err := (unsignedProvider{f.provider}).Transport().HelperInfo(context.Background()); err != nil {
		t.Fatal(err)
	}
}
