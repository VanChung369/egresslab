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

// rejectRepeatedKeys refuses a JSON document in which an object names a key twice. Decoders keep the
// last value, so two readers of one document could see two different profiles. Keys are compared as
// encoding/json matches them to fields: "route" and "Route" are one key.
func rejectRepeatedKeys(data []byte) error {
	type frame struct {
		keys    map[string]bool // nil in an array
		wantKey bool
	}

	decoder := json.NewDecoder(bytes.NewReader(data))

	var stack []*frame

	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return err
		}

		switch token {
		case json.Delim('{'):
			stack = append(stack, &frame{keys: map[string]bool{}, wantKey: true})
			continue
		case json.Delim('['):
			stack = append(stack, &frame{})
			continue
		case json.Delim('}'), json.Delim(']'):
			stack = stack[:len(stack)-1]
			if len(stack) > 0 && stack[len(stack)-1].keys != nil {
				stack[len(stack)-1].wantKey = true
			}
			continue
		}

		if len(stack) == 0 || stack[len(stack)-1].keys == nil {
			continue
		}

		top := stack[len(stack)-1]
		if !top.wantKey {
			top.wantKey = true
			continue
		}

		key, _ := token.(string)

		folded := foldKey(key)
		if top.keys[folded] {
			return fmt.Errorf("key %q repeated", key)
		}

		top.keys[folded] = true
		top.wantKey = false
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
