package control

import (
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	ProfileLockWait = 200 * time.Millisecond
	m.Run()
}
