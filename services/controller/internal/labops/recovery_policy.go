package labops

import (
	"fmt"
	"time"
)

// RecoveryPolicy is what the user approved for the automatic recovery of one profile's route: how
// many attempts it may make, and whether the address must stay the same. Nothing else is recovered
// automatically.
type RecoveryPolicy struct {
	Enabled     bool          `json:"enabled"`
	SameIP      bool          `json:"same_ip"`
	MaxAttempts int           `json:"max_attempts"`
	Window      time.Duration `json:"-"` // 0: attempts count for the supervisor's lifetime; else only those within it
}

const (
	RecoveryMaxAttempts = 20
	RecoveryMinWindow   = time.Hour
	RecoveryMaxWindow   = 7 * 24 * time.Hour
)

// DefaultRecoveryPolicy recovers nothing until the user enables it, and then keeps the address.
func DefaultRecoveryPolicy() RecoveryPolicy {
	return RecoveryPolicy{Enabled: false, SameIP: true, MaxAttempts: 3}
}

func (p RecoveryPolicy) Validate() error {
	if p.MaxAttempts < 1 || p.MaxAttempts > RecoveryMaxAttempts {
		return fmt.Errorf("recovery attempts must be 1 to %d", RecoveryMaxAttempts)
	}

	if p.Window != 0 && (p.Window < RecoveryMinWindow || p.Window > RecoveryMaxWindow) {
		return fmt.Errorf("the recovery window must be %s to %s", RecoveryMinWindow, RecoveryMaxWindow)
	}

	return nil
}

// RecoveryBudget counts the automatic attempts a policy allows: every attempt of the supervisor, or
// with a window only those started within the last window.
type RecoveryBudget struct {
	limit  int
	window time.Duration
	spent  []time.Time
}

func NewRecoveryBudget(policy RecoveryPolicy) *RecoveryBudget {
	return &RecoveryBudget{limit: policy.MaxAttempts, window: policy.Window}
}

func (b *RecoveryBudget) Used(now time.Time) int {
	if b.window > 0 {
		kept := b.spent[:0]

		for _, at := range b.spent {
			if now.Sub(at) < b.window {
				kept = append(kept, at)
			}
		}

		b.spent = kept
	}

	return len(b.spent)
}

func (b *RecoveryBudget) Exhausted(now time.Time) bool { return b.Used(now) >= b.limit }

func (b *RecoveryBudget) Spend(now time.Time) { b.spent = append(b.spent, now) }

func (b *RecoveryBudget) Limit() int { return b.limit }

func (b *RecoveryBudget) Window() time.Duration { return b.window }
