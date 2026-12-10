package desktop

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	secretMarker = "EGRESSLAB-TEST-SECRET-6f1d"
	configMarker = "EGRESSLAB-TEST-CONFIG-91c0"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &logged
}

func TestFailedOperationsLogNoErrorText(t *testing.T) {
	logged := captureLog(t)
	leaky := labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "[Interface]\nPrivateKey = "+secretMarker+"\n")

	engine := &fakeEngine{stage: func([]byte, Step) (string, error) { return "", leaky }}
	m := newTestManager(t, t.TempDir(), engine)

	op, err := m.Submit(OperationRequest{Kind: OpImportConfig, ProfileID: testProfile,
		RuntimeID: "runtime_00000000000000000000000000000001", Config: []byte("[Interface]\nPrivateKey = " + configMarker + "\n")})
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()

	m.track(OpRecoverProfile, testProfile).finish(context.Background(), leaky)

	text := logged.String()
	if strings.Contains(text, secretMarker) || strings.Contains(text, configMarker) || !strings.Contains(text, "id="+op.ID) ||
		strings.Count(text, "code="+labruntime.CodeRuntimeUnavailable) != 2 {
		t.Fatalf("log:\n%s", text)
	}
}
