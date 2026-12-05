package types

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"slices"
	"unicode/utf8"
)

// validateJSON rejects JSON the Legacy Amino JSON sign mode would alter (see validateEscapesAndKeys),
// so one signature cannot cover byte-distinct messages.
func validateJSON(bz []byte) error {
	if !json.Valid(bz) {
		return ErrInvalid
	}
	if !utf8.Valid(bz) {
		return ErrInvalid.Wrap("invalid utf-8")
	}
	return validateEscapesAndKeys(bz)
}

// validateEscapesAndKeys rejects unpaired UTF-16 surrogate escapes and duplicate object keys
// (compared decoded). The given bytes must be valid JSON.
func validateEscapesAndKeys(bz []byte) error {
	var (
		keys       [][]byte // keys of all open objects
		containers []int    // per open container, index into keys where its keys start, or -1 for arrays
	)
	for i := 0; i < len(bz); i++ {
		switch bz[i] {
		case '{':
			containers = append(containers, len(keys))
		case '[':
			containers = append(containers, -1)
		case '}':
			start := containers[len(containers)-1]
			containers = containers[:len(containers)-1]
			objKeys := keys[start:]
			slices.SortFunc(objKeys, bytes.Compare)
			for j := 1; j < len(objKeys); j++ {
				if bytes.Equal(objKeys[j-1], objKeys[j]) {
					return ErrInvalid.Wrap("duplicate object key")
				}
			}
			keys = keys[:start]
		case ']':
			containers = containers[:len(containers)-1]
		case '"':
			end, escaped, err := scanString(bz, i)
			if err != nil {
				return err
			}
			if isObjectKey(bz, end) {
				key := bz[i+1 : end]
				if escaped {
					var s string
					if err := json.Unmarshal(bz[i:end+1], &s); err != nil {
						return ErrInvalid
					}
					key = []byte(s)
				}
				keys = append(keys, key)
			}
			i = end
		}
	}
	return nil
}

// scanString returns the closing quote index of the string at bz[start] and whether it has escapes.
// A high surrogate escape must be immediately followed by a low surrogate escape; any other is rejected.
func scanString(bz []byte, start int) (int, bool, error) {
	escaped := false
	for i := start + 1; i < len(bz); i++ {
		switch bz[i] {
		case '"':
			return i, escaped, nil
		case '\\':
			escaped = true
			if bz[i+1] != 'u' {
				i++ // skip the escaped character
				continue
			}
			switch r := hexRune(bz[i+2 : i+6]); {
			case r >= 0xD800 && r <= 0xDBFF:
				if len(bz) < i+12 || bz[i+6] != '\\' || bz[i+7] != 'u' {
					return 0, false, ErrInvalid.Wrap("unpaired utf-16 surrogate")
				}
				if low := hexRune(bz[i+8 : i+12]); low < 0xDC00 || low > 0xDFFF {
					return 0, false, ErrInvalid.Wrap("unpaired utf-16 surrogate")
				}
				i += 11
			case r >= 0xDC00 && r <= 0xDFFF:
				return 0, false, ErrInvalid.Wrap("unpaired utf-16 surrogate")
			default:
				i += 5
			}
		}
	}
	return 0, false, ErrInvalid
}

// isObjectKey returns true when the string that ends at bz[end] is followed by a colon
func isObjectKey(bz []byte, end int) bool {
	for i := end + 1; i < len(bz); i++ {
		switch bz[i] {
		case ' ', '\t', '\n', '\r':
		case ':':
			return true
		default:
			return false
		}
	}
	return false
}

// hexRune decodes the 4 hex digits of a \uXXXX escape
func hexRune(digits []byte) rune {
	var b [2]byte
	if _, err := hex.Decode(b[:], digits); err != nil {
		return utf8.RuneError
	}
	return rune(b[0])<<8 | rune(b[1])
}
