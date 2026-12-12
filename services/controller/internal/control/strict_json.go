package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// RejectRepeatedKeys refuses a JSON document in which an object names a key twice. Decoders keep the
// last value, so two readers of one document could see two different profiles. Keys are compared as
// encoding/json matches them to fields: "route" and "Route" are one key. Only keys are copied, never
// a value: a request body may carry a secret its reader clears.
func RejectRepeatedKeys(data []byte) error {
	return rejectRepeatedKeys(data, false)
}

// rejectRepeatedKeys compares the outermost object's keys alone when outermost is set: a desktop
// request line's body is its handler's to refuse.
func rejectRepeatedKeys(data []byte, outermost bool) error {
	if !json.Valid(data) {
		return errors.New("invalid JSON")
	}

	type frame struct {
		keys    map[string]bool // nil in an array
		wantKey bool
	}

	var stack []frame

	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '{':
			stack = append(stack, frame{keys: map[string]bool{}, wantKey: true})
		case '[':
			stack = append(stack, frame{})
		case '}', ']':
			stack = stack[:len(stack)-1]
		case ',':
			if top := &stack[len(stack)-1]; top.keys != nil {
				top.wantKey = true
			}
		case '"':
			end := i + 1
			for data[end] != '"' {
				if data[end] == '\\' {
					end++
				}
				end++
			}

			if len(stack) > 0 && stack[len(stack)-1].wantKey && (!outermost || len(stack) == 1) {
				top := &stack[len(stack)-1]

				var key string
				if err := json.Unmarshal(data[i:end+1], &key); err != nil {
					return err
				}

				folded := foldKey(key)
				if top.keys[folded] {
					return fmt.Errorf("key %q repeated", key)
				}

				top.keys[folded] = true
				top.wantKey = false
			}

			i = end
		}
	}

	return nil
}

// rejectNull refuses a null anywhere in a JSON document, and an invalid document. No writer of the state
// ever wrote a null, and in an optional field it would read as the field's absence.
func rejectNull(data []byte) error {
	if !json.Valid(data) {
		return errors.New("invalid JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if token == nil {
			return errors.New("null value")
		}
	}
}

// foldKey is encoding/json's case folding of a field name: ASCII upper case, and the smallest rune of
// each other rune's fold set.
func foldKey(key string) string {
	var folded strings.Builder

	for _, r := range key {
		if 'a' <= r && r <= 'z' {
			r -= 'a' - 'A'
		} else if r >= utf8.RuneSelf {
			for {
				next := unicode.SimpleFold(r)
				if next <= r {
					r = next
					break
				}
				r = next
			}
		}

		folded.WriteRune(r)
	}

	return folded.String()
}
