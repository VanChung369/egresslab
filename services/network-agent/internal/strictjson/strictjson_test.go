package strictjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
)

func TestRejectRepeatedKeys(t *testing.T) {
	for _, good := range []string{
		`{"a": {"b": [1, {"b": 2}]}, "c": "a"}`, `[]`, `"x"`, ` {"a":"\"a\"","b":"a\\"} `, `{"a":{},"b":[]}`,
		strings.Repeat("[", MaxDepth+1) + strings.Repeat("]", MaxDepth+1),
	} {
		if err := RejectRepeatedKeys([]byte(good)); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}

	for _, bad := range []string{
		`{"a": 1, "a": 2}`, `[{"x": {"k": 1, "K": 2}}]`, `{"kK": 1}`, `{"\u00e9": 1}`, `{"a\u0041": 1, "aa": 2}`,
		strings.Repeat("[", MaxDepth+2) + strings.Repeat("]", MaxDepth+2),
		strings.Repeat("[", MaxDepth+1) + "1" + strings.Repeat("]", MaxDepth+1),
	} {
		if err := RejectRepeatedKeys([]byte(bad)); !errors.Is(err, ErrMembers) {
			t.Errorf("%s: %v", bad, err)
		}
	}

	for _, invalid := range []string{``, `{"a": 1} {}`, `{"a": `, `{"a" 1}`, `nope`} {
		if err := RejectRepeatedKeys([]byte(invalid)); err == nil || errors.Is(err, ErrMembers) {
			t.Errorf("%s: %v", invalid, err)
		}
	}
}

func TestRejectRepeatedKeysLeavesValuesAlone(t *testing.T) {
	data := []byte(`{"config":"W0ludGVyZmFjZV0K","n":[1,2]}`)
	before := bytes.Clone(data)

	if err := RejectRepeatedKeys(data); err != nil || !bytes.Equal(data, before) {
		t.Fatalf("%v %q", err, data)
	}
}

func TestRejectRepeatedKeysMatchesTheTokenWalker(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))

	for range 20000 {
		doc := randomJSON(r, 0)
		if r.IntN(10) == 0 {
			doc = strings.Repeat("[", 62+r.IntN(5)) + doc + strings.Repeat("]", 62+r.IntN(5))
		}
		compareWithWalker(t, []byte(doc))
	}
}

func FuzzRejectRepeatedKeys(f *testing.F) {
	for _, seed := range []string{`{"a":1,"A":2}`, `[{"k":{"k":1}}]`, `{"é":1}`, `"x"`, `{"a":"}\"{"}`} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, data []byte) { compareWithWalker(t, data) })
}

func compareWithWalker(t *testing.T, data []byte) {
	t.Helper()

	got, want := RejectRepeatedKeys(data), walkerRejectRepeatedKeys(data)
	if (got == nil) != (want == nil) || (json.Valid(data) && errors.Is(got, ErrMembers) != errors.Is(want, errWalkerMembers)) {
		t.Fatalf("%q: got %v, the token walker %v", data, got, want)
	}
}

var keyChoices = []string{"a", "A", "b", "k", "K", "kK", `\u0041`, `\u00e9`, "é", `\"`, "ſ", `\u212a`}

func randomJSON(r *rand.Rand, depth int) string {
	switch n := r.IntN(8); {
	case depth > 4 || n < 3:
		return []string{`1`, `-2.5e3`, `true`, `null`, `"v"`, `"\"}{"`, `"é"`}[r.IntN(7)]
	case n < 6:
		var b strings.Builder
		b.WriteString("{")
		for i := range r.IntN(4) {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(`"` + keyChoices[r.IntN(len(keyChoices))] + `": ` + randomJSON(r, depth+1))
		}
		b.WriteString("}")
		return b.String()
	default:
		parts := make([]string, r.IntN(4))
		for i := range parts {
			parts[i] = randomJSON(r, depth+1)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
}

var errWalkerMembers = errors.New("walker members")

func walkerRejectRepeatedKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()

	if err := walkKeys(decoder, 0); err != nil {
		return err
	}

	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("trailing JSON data")
	}

	return nil
}

func walkKeys(d *json.Decoder, depth int) error {
	token, err := d.Token()
	if err != nil {
		return err
	}

	if depth > MaxDepth {
		return errWalkerMembers
	}

	switch token {
	case json.Delim('{'):
		seen := map[string]bool{}

		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}

			name, _ := key.(string)
			folded := strings.ToLower(name)

			if seen[folded] || !isASCII(name) {
				return errWalkerMembers
			}

			seen[folded] = true

			if err := walkKeys(d, depth+1); err != nil {
				return err
			}
		}

	case json.Delim('['):
		for d.More() {
			if err := walkKeys(d, depth+1); err != nil {
				return err
			}
		}

	default:
		return nil
	}

	_, err = d.Token()

	return err
}
