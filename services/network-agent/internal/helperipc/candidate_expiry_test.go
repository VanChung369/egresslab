package helperipc

import (
	"testing"
	"time"
)

func TestCandidateExpiryWithinTTL(t *testing.T) {
	observed := time.Unix(1795500000, 0).UTC()

	for _, tt := range []struct {
		expires, want time.Duration
	}{
		{59 * time.Second, 59 * time.Second},
		{verifiedProbeEvidenceTTL, verifiedProbeEvidenceTTL},
		// A wall-clock step back after the evidence was accepted.
		{verifiedProbeEvidenceTTL + 300*time.Millisecond, verifiedProbeEvidenceTTL},
	} {
		got := candidateExpiry(observed, observed.Add(tt.expires))
		if !got.Equal(observed.Add(tt.want)) {
			t.Fatalf("expiry %s: got %s", tt.expires, got.Sub(observed))
		}

		c := CandidateInfo{ObservedAt: observed, ExpiresAt: got}
		if c.ExpiresAt.Sub(c.ObservedAt) > verifiedProbeEvidenceTTL {
			t.Fatal("a receipt would claim more than the evidence's TTL")
		}
	}
}
