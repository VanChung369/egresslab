package labops

import (
	"testing"
	"time"
)

func TestHelperBoundsOutlastHelperctl(t *testing.T) {
	for name, bound := range map[string][2]time.Duration{
		"step":              {HelperStepBound, helperctlCallLimit},
		"probe":             {HelperProbeBound, helperctlProbeLimit},
		"long binding wait": {DefaultLongBindingWait, helperctlProbeLimit},
	} {
		if bound[0] <= bound[1] {
			t.Errorf("%s %v ends before helperctl's own %v", name, bound[0], bound[1])
		}
	}
}
