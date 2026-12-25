package xiaohongshu

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

var assignment = regexp.MustCompile(`window\.__INITIAL_STATE__\s*=\s*`)

// readState decodes the data that the page's own scripts work with.
func readState(page []byte) (any, error) {
	document, err := goquery.NewDocumentFromReader(bytes.NewReader(page))
	if err != nil {
		return nil, err
	}
	for _, element := range document.Find("script").EachIter() {
		script := element.Text()
		if !strings.Contains(script, "window.__INITIAL_STATE__") {
			continue
		}
		match := assignment.FindStringIndex(script)
		if match == nil {
			return nil, apperr.New(502, "Initial state assignment not found")
		}
		return decodeObject(script[match[1]:])
	}
	return nil, apperr.New(502, "Xiaohongshu did not provide page data; the post may be unavailable or require login.")
}

// decodeObject decodes the object at the start of script. It is JavaScript: code
// follows it, and undefined, NaN and Infinity stand where JSON needs null.
func decodeObject(script string) (any, error) {
	var object strings.Builder
	for depth := 0; script != ""; {
		size := tokenSize(script)
		token := script[:size]
		script = script[size:]
		switch token {
		case "{":
			depth++
		case "}":
			depth--
		case "undefined", "NaN", "Infinity", "-Infinity":
			token = "null"
		}
		object.WriteString(token)
		if token == "}" && depth == 0 {
			var state any
			decoder := json.NewDecoder(strings.NewReader(object.String()))
			decoder.UseNumber()
			if decoder.Decode(&state) != nil {
				return nil, apperr.New(502, "Failed to parse Xiaohongshu page data")
			}
			return state, nil
		}
	}
	return nil, apperr.New(502, "Initial state is not a complete JSON object")
}

// tokenSize is the length of the quoted string or the word that text starts
// with, and 1 for anything else.
func tokenSize(text string) int {
	if text[0] != '"' {
		rest := strings.TrimLeft(text, "-_0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz")
		return max(1, len(text)-len(rest))
	}
	for i := 1; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(text)
}

// The site does not keep to one type for a value, so the functions below read
// what they can and take the rest as missing.

// at follows keys from one object to the next.
func at(value any, keys ...string) any {
	for _, key := range keys {
		fields, _ := value.(map[string]any)
		value = fields[key]
	}
	return value
}

func list(value any) []any {
	items, _ := value.([]any)
	return items
}

// text is the first of values that is neither missing nor empty nor 0.
func text(values ...any) string {
	for _, value := range values {
		switch value := value.(type) {
		case string:
			if value != "" {
				return value
			}
		case json.Number:
			if value != "0" {
				return value.String()
			}
		}
	}
	return ""
}

// number is value as a number in the answer: 0 if it is missing, null if it is
// text such as "10+".
func number(value any) any {
	switch value := value.(type) {
	case json.Number:
		return value
	case string:
		value = strings.TrimSpace(value)
		if value == "" {
			return 0
		}
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return nil
		}
		return parsed
	}
	return 0
}
