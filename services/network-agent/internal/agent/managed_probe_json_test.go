package agent

import "testing"

func TestDecodeProbeJSONRefusesTrailingData(t *testing.T) {
	var target map[string]any

	for _, data := range []string{`{"a":1}}`, `{"a":1} ]`, `{"a":1} {}`} {
		if err := decodeProbeJSON([]byte(data), &target); err == nil {
			t.Fatalf("trailing data accepted: %s", data)
		}
	}

	if err := decodeProbeJSON([]byte("{\"a\":1}\n"), &target); err != nil {
		t.Fatalf("a trailing newline refused: %v", err)
	}
}
