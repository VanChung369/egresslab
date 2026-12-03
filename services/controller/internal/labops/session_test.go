package labops

import (
	"testing"
	"time"
)

func TestBindingWaits(t *testing.T) {
	var zero Session
	if zero.bindingWait() != DefaultBindingWait || zero.longBindingWait() != DefaultLongBindingWait {
		t.Fatalf("zero waits = %v, %v", zero.bindingWait(), zero.longBindingWait())
	}

	set := Session{BindingWait: time.Millisecond, LongBindingWait: 2 * time.Millisecond}
	if set.bindingWait() != time.Millisecond || set.longBindingWait() != 2*time.Millisecond {
		t.Fatalf("caller waits = %v, %v", set.bindingWait(), set.longBindingWait())
	}
}
