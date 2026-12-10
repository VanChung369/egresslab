// Package strictjson refuses JSON that decoding into a map or struct would silently collapse.
package strictjson

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

const MaxDepth = 64

var (
	ErrMembers = errors.New("repeated, non-ASCII or too deeply nested JSON member")
	errSyntax  = errors.New("invalid JSON")
)

// RejectRepeatedKeys refuses an object repeating a member name, compared ASCII case-insensitively as
// encoding/json matches struct fields, a member name outside ASCII, and a value nested deeper than
// MaxDepth. Only member names are copied, never a value: a frame may carry a config its reader clears.
func RejectRepeatedKeys(data []byte) error {
	if !json.Valid(data) {
		return errSyntax
	}

	type container struct {
		keys    map[string]bool // nil in an array
		wantKey bool
	}

	var stack []container

	for i := 0; i < len(data); i++ {
		switch data[i] {
		case ' ', '\t', '\n', '\r', ':':
			continue
		case '}', ']':
			stack = stack[:len(stack)-1]
			continue
		case ',':
			if top := &stack[len(stack)-1]; top.keys != nil {
				top.wantKey = true
			}
			continue
		}

		key := data[i] == '"' && len(stack) > 0 && stack[len(stack)-1].wantKey
		if !key && len(stack) > MaxDepth {
			return ErrMembers
		}

		switch data[i] {
		case '{':
			stack = append(stack, container{keys: map[string]bool{}, wantKey: true})
		case '[':
			stack = append(stack, container{})
		case '"':
			end := i + 1
			for data[end] != '"' {
				if data[end] == '\\' {
					end++
				}
				end++
			}

			if key {
				top := &stack[len(stack)-1]

				var name string
				if err := json.Unmarshal(data[i:end+1], &name); err != nil {
					return errSyntax
				}

				folded := strings.ToLower(name)
				if top.keys[folded] || !isASCII(name) {
					return ErrMembers
				}

				top.keys[folded] = true
				top.wantKey = false
			}

			i = end
		}
	}

	return nil
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}

	return true
}
