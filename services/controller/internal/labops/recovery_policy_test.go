package labops

import (
	"testing"
	"time"
)

// Without a window every attempt counts for good; with one, only those within it.
func TestRecoveryBudget(t *testing.T) {
	at := time.Unix(1795500000, 0)

	lifetime := NewRecoveryBudget(RecoveryPolicy{MaxAttempts: 2})
	lifetime.Spend(at)
	lifetime.Spend(at.Add(time.Hour))

	if !lifetime.Exhausted(at.Add(30 * 24 * time.Hour)) {
		t.Fatal("a lifetime budget refilled")
	}

	windowed := NewRecoveryBudget(RecoveryPolicy{MaxAttempts: 2, Window: 24 * time.Hour})
	windowed.Spend(at)
	windowed.Spend(at.Add(time.Hour))

	switch {
	case !windowed.Exhausted(at.Add(23 * time.Hour)):
		t.Fatal("two attempts within the window left room")
	case windowed.Exhausted(at.Add(24 * time.Hour)):
		t.Fatal("an attempt older than the window still counted")
	case windowed.Used(at.Add(25*time.Hour)) != 0:
		t.Fatalf("used %d after the window", windowed.Used(at.Add(25*time.Hour)))
	}
}

func TestRecoveryPolicy(t *testing.T) {
	if p := DefaultRecoveryPolicy(); p.Enabled || !p.SameIP || p.MaxAttempts != 3 || p.Window != 0 || p.Validate() != nil {
		t.Fatalf("default %+v", p)
	}

	for _, p := range []RecoveryPolicy{
		{MaxAttempts: 0},
		{MaxAttempts: RecoveryMaxAttempts + 1},
		{MaxAttempts: 1, Window: time.Minute},
		{MaxAttempts: 1, Window: RecoveryMaxWindow + time.Hour},
	} {
		if p.Validate() == nil {
			t.Errorf("%+v accepted", p)
		}
	}

	for _, p := range []RecoveryPolicy{{MaxAttempts: 1}, {MaxAttempts: RecoveryMaxAttempts, Window: RecoveryMinWindow}} {
		if err := p.Validate(); err != nil {
			t.Errorf("%+v refused: %v", p, err)
		}
	}
}
