//go:build acceptancelinger

package desktop

import (
	"testing"
	"time"
)

func TestAcceptanceLingerOnlyForItsEndpoint(t *testing.T) {
	for _, c := range []struct {
		name, value string
		lingers     bool
	}{
		{"its endpoint", "proxy_0000000000000001=300ms", true},
		{"another endpoint", "proxy_0000000000000002=300ms", false},
		{"unset", "", false},
		{"no duration", "proxy_0000000000000001", false},
		{"invalid duration", "proxy_0000000000000001=soon", false},
		{"negative duration", "proxy_0000000000000001=-1s", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("EGRESSLAB_ACCEPTANCE_LINGER", c.value)

			start := time.Now()
			lingerAfterClients("proxy_0000000000000001")

			if took := time.Since(start); (took >= 300*time.Millisecond) != c.lingers {
				t.Fatalf("took %v, lingers %v", took, c.lingers)
			}
		})
	}
}
