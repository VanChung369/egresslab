package desktop

import (
	"context"
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func TestAProbeFailureAfterTheTunnelIsClassifiedByItsCode(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want OperationStatus
	}{
		{labruntime.Errorf(labruntime.CodeStateUncertain, "probe faulted the lab"), OpUncertain},
		{labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "helperctl killed"), OpUncertain},
		{labruntime.Errorf(labruntime.CodeLabFaulted, "lab faulted"), OpFailed},
	} {
		f := newEngineFixture(t, "")
		f.ops.errs["ProbeEgressMulti"] = []error{tc.err}

		_, err := f.connect(testStage)
		last := f.steps[len(f.steps)-1]

		if status, _ := classify(err, last == "verify_egress!"); last != "verify_egress!" || status != tc.want {
			t.Errorf("%v: %s at %s", tc.err, status, last)
		}
	}

	f := newEngineFixture(t, "")
	evidence := labruntime.Errorf(labruntime.CodeEvidenceUnavailable, "no answer")
	f.ops.errs["ProbeEgressMulti"] = []error{evidence, evidence, evidence, evidence}

	if _, err := f.connect(testStage); labruntime.ErrorCode(err) != labruntime.CodeEvidenceUnavailable {
		t.Fatalf("probe without evidence: %v", err)
	} else if status, _ := classify(err, true); status != OpFailed {
		t.Fatalf("a probe without evidence reads %s", status)
	}
}

func TestALostRecordAfterAMutatingStepIsUncertain(t *testing.T) {
	for name, tc := range map[string]struct {
		steps      [][2]any
		status     OperationStatus
		code, step string
	}{
		"lease confirmation": {[][2]any{{"reserve_ip", true}, {"confirm_lease", false}}, OpUncertain,
			labruntime.CodeStateUncertain, "confirm_lease"},
		"retirement confirmation": {[][2]any{{"release_reservation", true}, {"confirm_retirement", true}}, OpUncertain,
			labruntime.CodeStateUncertain, "confirm_retirement"},
		"first step":   {[][2]any{{"create_lab", true}}, OpFailed, CodeOperationStore, "create_lab"},
		"after a read": {[][2]any{{"read_stage", false}, {"create_lab", true}}, OpFailed, CodeOperationStore, "create_lab"},
	} {
		t.Run(name, func(t *testing.T) {
			last := len(tc.steps) - 1
			engine := &fakeEngine{connect: func(_ context.Context, step Step) (string, error) {
				for i, s := range tc.steps {
					if i == last {
						failing.Store(true)
						defer failing.Store(false)
					}
					if err := step(s[0].(string), s[1].(bool)); err != nil {
						return "", err
					}
				}
				return "", nil
			}}

			m := newTestManager(t, t.TempDir(), engine)
			m.Wait()

			accepted, err := m.Submit(connectRequest)
			if err != nil {
				t.Fatal(err)
			}
			m.Wait()

			op, _, err := m.Operation(accepted.ID)
			if err != nil || op.Status != tc.status || op.ErrorCode != tc.code || op.Step != tc.step {
				t.Fatalf("%+v %v", op, err)
			}
		})
	}
}

func TestALostRecoveryRecordAfterAMutatingStepIsUncertain(t *testing.T) {
	m := newTestManager(t, t.TempDir(), &fakeEngine{})
	m.Wait()

	op := m.track(OpRecoverProfile, testProfile)
	if err := op.step("release", true); err != nil {
		t.Fatal(err)
	}

	failing.Store(true)
	err := op.step("attempt", true)
	failing.Store(false)

	if labruntime.ErrorCode(err) != labruntime.CodeStateUncertain {
		t.Fatalf("lost record after a release: %v", err)
	}

	op.finish(context.Background(), err)

	if op.op.Status != OpUncertain {
		t.Fatalf("recovery reads %s", op.op.Status)
	}

	fresh := m.track(OpRecoverProfile, testProfile)
	failing.Store(true)
	err = fresh.step("release", true)
	failing.Store(false)

	if labruntime.ErrorCode(err) != CodeOperationStore {
		t.Fatalf("lost first record: %v", err)
	}

	fresh.finish(context.Background(), err)

	if fresh.op.Status != OpFailed {
		t.Fatalf("an unrecorded first step reads %s", fresh.op.Status)
	}
}
