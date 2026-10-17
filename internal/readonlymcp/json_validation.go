package readonlymcp

import (
	"bytes"
	"encoding/json"
	"io"
	"unicode/utf8"
)

// Validate JSON before decoding maps or structs: encoding/json otherwise
// accepts duplicate object keys and keeps only the last value.
func validJSONStructure(raw []byte, allowNull bool) bool {
	if !utf8.Valid(raw) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if !validJSONValue(decoder, allowNull, 0) {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}

func validJSONValue(decoder *json.Decoder, allowNull bool, depth int) bool {
	if depth > 16 {
		return false
	}
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	if token == nil {
		return allowNull
	}
	delimiter, compound := token.(json.Delim)
	if !compound {
		return true
	}
	switch delimiter {
	case '{':
		seen := map[string]bool{}
		for decoder.More() {
			key, err := decoder.Token()
			name, ok := key.(string)
			if err != nil || !ok || seen[name] {
				return false
			}
			seen[name] = true
			if !validJSONValue(decoder, allowNull, depth+1) {
				return false
			}
		}
		end, err := decoder.Token()
		return err == nil && end == json.Delim('}')
	case '[':
		for decoder.More() {
			if !validJSONValue(decoder, allowNull, depth+1) {
				return false
			}
		}
		end, err := decoder.Token()
		return err == nil && end == json.Delim(']')
	default:
		return false
	}
}
