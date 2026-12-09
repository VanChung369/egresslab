package desktop

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func TestEventFieldsCanOnlyNameResources(t *testing.T) {
	allowed := []string{"id", "timestamp", "level", "code", "profile_id", "runtime_id", "endpoint_id", "operation_id",
		"reservation_id", "error_code"}

	event := reflect.TypeFor[Event]()
	names := []string{}

	for i := range event.NumField() {
		field := event.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		names = append(names, name)

		if field.Anonymous || (field.Type.Kind() != reflect.String && field.Type != reflect.TypeFor[time.Time]()) {
			t.Errorf("event field %s is a %s", field.Name, field.Type)
		}
	}

	slices.Sort(names)
	slices.Sort(allowed)

	if !slices.Equal(names, allowed) {
		t.Fatalf("event fields %v, allowed %v", names, allowed)
	}
}

func eventsJSON(t *testing.T, events *eventLog, ops ...Operation) []byte {
	t.Helper()

	view := events.since(0)

	for _, op := range ops {
		if !slices.ContainsFunc(view.Items, func(e Event) bool { return e.OperationID == op.ID && e.ErrorCode == op.ErrorCode }) {
			t.Fatalf("no event for %s %s: %+v", op.Kind, op.Status, view.Items)
		}
	}

	body, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}

	return body
}

func runOperation(t *testing.T, m *Manager, r OperationRequest) Operation {
	t.Helper()

	op, err := m.Submit(r)
	if err != nil {
		t.Fatalf("%s: %v", r.Kind, err)
	}

	m.Wait()

	done, ok, _ := m.Operation(op.ID)
	if !ok {
		t.Fatalf("%s: lost", r.Kind)
	}

	return done
}

func TestEventsOfAnImportHoldNoConfig(t *testing.T) {
	key := base64.StdEncoding.EncodeToString([]byte("secret-key-material-never-echoed"))
	secret := "[Interface]\nPrivateKey = " + key + "\n"
	refuse := false

	engine := &fakeEngine{stage: func(config []byte, step Step) (string, error) {
		if err := step("stage_config", true); err != nil {
			return "", err
		}

		if refuse {
			return "", labruntime.Errorf(labruntime.CodeConfigInvalid, "refused "+string(config))
		}

		return testStage, nil
	}}

	events := newEventLog(time.Now)
	m := newManager(t.TempDir(), engine, &sync.Mutex{}, time.Now, nil, events, nil)
	t.Cleanup(m.Wait)
	m.Wait()

	importConfig := func() Operation {
		return runOperation(t, m, OperationRequest{Kind: OpImportConfig, ProfileID: testProfile, RuntimeID: testRuntime,
			Config: []byte(secret)})
	}

	staged := importConfig()
	refuse = true
	refused := importConfig()

	if staged.Status != OpSucceeded || refused.Status != OpFailed || refused.ErrorCode != labruntime.CodeConfigInvalid {
		t.Fatalf("staged %+v, refused %+v", staged, refused)
	}

	body := eventsJSON(t, events, staged, refused)

	for _, part := range []string{"[Interface]", "PrivateKey", key, key[:16], base64.StdEncoding.EncodeToString([]byte(secret))[:16]} {
		if bytes.Contains(body, []byte(part)) {
			t.Fatalf("an event holds the config: %s", body)
		}
	}
}

func TestEventsOfAConnectionCheckAndARotationHoldNoSecret(t *testing.T) {
	f := newCheckFixture(t)
	keys := fakeKeys{seed: 7}
	events := newEventLog(time.Now)

	gate := &sync.Mutex{}
	f.engine.gate = gate
	f.engine.endpoints.events = events

	m := newManager(f.dataDir, unreconciled{f.engine}, gate, time.Now, nil, events, nil)
	t.Cleanup(m.Wait)
	m.Wait()

	before, err := control.LoadEndpointCredentials(f.dataDir, keys, f.endpointID)
	if err != nil {
		t.Fatal(err)
	}

	const checkURL = "https://example.com/ip?session=d1f0c9e2"
	const mismatchedIPv4 = "192.0.2.11"

	check := OperationRequest{Kind: OpCheckConnection, EndpointID: f.endpointID, CheckURL: checkURL}

	checked := runOperation(t, m, check)
	f.answer.Store(mismatchedIPv4 + "\n")
	mismatched := runOperation(t, m, check)
	stopped := runOperation(t, m, OperationRequest{Kind: OpStopProxy, EndpointID: f.endpointID})
	rotated := runOperation(t, m, OperationRequest{Kind: OpRotateCredentials, EndpointID: f.endpointID})

	if checked.Status != OpSucceeded || checked.EgressIP != checkedIPv4 || mismatched.ErrorCode != CodeEgressMismatch ||
		stopped.Status != OpSucceeded || rotated.Status != OpSucceeded {
		t.Fatalf("checked %+v, mismatched %+v, stopped %+v, rotated %+v", checked, mismatched, stopped, rotated)
	}

	after, err := control.LoadEndpointCredentials(f.dataDir, keys, f.endpointID)
	if err != nil || after == before {
		t.Fatalf("credentials kept: %v", err)
	}

	f.proxy.mu.Lock()
	sentPassword := f.proxy.password
	f.proxy.mu.Unlock()

	if sentPassword != before.Password {
		t.Fatal("the check did not use the endpoint's credentials")
	}

	body := eventsJSON(t, events, checked, mismatched, stopped, rotated)

	parsed, err := url.Parse(checkURL)
	if err != nil {
		t.Fatal(err)
	}

	for _, secret := range []string{checkURL, parsed.Host, parsed.RawQuery, checkedIPv4, mismatchedIPv4,
		before.Username, before.Password, after.Username, after.Password} {
		if bytes.Contains(body, []byte(secret)) {
			t.Fatalf("an event holds %q: %s", secret, body)
		}
	}
}
