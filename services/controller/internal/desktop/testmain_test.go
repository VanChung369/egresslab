package desktop

import (
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

func TestMain(m *testing.M) {
	control.ProfileLockWait = 200 * time.Millisecond
	m.Run()
}
