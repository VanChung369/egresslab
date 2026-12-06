package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const maxJSONDepth = 64

var errJSONMembers = errors.New("repeated, non-ASCII or too deeply nested JSON member")

// requireUniqueKeys refuses kernel JSON that decoding into a map or struct would silently collapse: an
// object repeating a member name, compared ASCII case-insensitively as encoding/json matches struct
// fields, or naming one outside ASCII.
func requireUniqueKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()

	if err := walkUniqueKeys(decoder, 0); err != nil {
		return err
	}

	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("trailing JSON data")
	}

	return nil
}

func walkUniqueKeys(d *json.Decoder, depth int) error {
	token, err := d.Token()
	if err != nil {
		return err
	}

	if depth > maxJSONDepth {
		return errJSONMembers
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
				return errJSONMembers
			}

			seen[folded] = true

			if err := walkUniqueKeys(d, depth+1); err != nil {
				return err
			}
		}

	case json.Delim('['):
		for d.More() {
			if err := walkUniqueKeys(d, depth+1); err != nil {
				return err
			}
		}

	default:
		return nil
	}

	_, err = d.Token()

	return err
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}

	return true
}
