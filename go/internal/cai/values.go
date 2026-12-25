package cai

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

// Character.AI documents none of its answers and changes them at will, so they
// are read without a fixed shape: what is missing or odd counts as empty.

// decode reads one JSON value.
func decode(data []byte) (value any, err error) {
	if !json.Valid(data) { // A decoder would ignore what follows the value.
		return nil, errors.New("invalid JSON")
	}
	err = decoder(data).Decode(&value)
	return value, err
}

// decoder keeps every digit of the numbers.
func decoder(data []byte) *json.Decoder {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder
}

// at follows names into nested objects. It returns nil when there is nothing.
func at(value any, names ...string) any {
	for _, name := range names {
		members, _ := value.(map[string]any)
		value = members[name]
	}
	return value
}

// first is the first of values that exists.
func first(values ...any) any {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// text reads a text; anything else is empty.
func text(value any) string {
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

// written is a text, or a number as it was written.
func written(value any) string {
	if number, ok := value.(json.Number); ok {
		return number.String()
	}
	text, _ := value.(string)
	return text
}
