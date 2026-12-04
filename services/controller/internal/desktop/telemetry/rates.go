package telemetry

import "math"

// Rate is per second.
type Rate struct {
	Upload   float64 `json:"upload"`
	Download float64 `json:"download"`
	Accepts  float64 `json:"accepts"`
	Failures float64 `json:"failures"`
}

// Between matches the app's calculateRate: two listeners, no elapsed time or a counter that went down
// give no rate rather than a spike.
func Between(previous, current Sample) (Rate, bool) {
	if previous.ListenerID == "" || previous.ListenerID != current.ListenerID {
		return Rate{}, false
	}

	elapsed := current.SampledAt.Sub(previous.SampledAt).Seconds()

	sent := current.BytesSent - previous.BytesSent
	received := current.BytesReceived - previous.BytesReceived
	accepted := current.Accepted - previous.Accepted
	failed := current.Failures - previous.Failures

	if math.IsNaN(elapsed) || math.IsInf(elapsed, 0) || elapsed <= 0 || sent < 0 || received < 0 || accepted < 0 || failed < 0 {
		return Rate{}, false
	}

	return Rate{
		Upload:   float64(sent) / elapsed,
		Download: float64(received) / elapsed,
		Accepts:  float64(accepted) / elapsed,
		Failures: float64(failed) / elapsed,
	}, true
}
