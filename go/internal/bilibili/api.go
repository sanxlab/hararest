package bilibili

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

const api = "https://api.bilibili.com"

// ask calls the API at path, and at fallback when Bilibili blocks the first.
func (s *Service) ask(ctx context.Context, path, fallback, query string) (data any, err error) {
	data, blocked, err := s.call(ctx, path+"?"+query)
	if blocked {
		data, _, err = s.call(ctx, fallback+"?"+query)
	}
	return data, err
}

func (s *Service) call(ctx context.Context, path string) (data any, blocked bool, err error) {
	response, err := s.client.Do(ctx, netguard.Request{URL: api + path, Header: s.apiHeaders})
	if err != nil {
		return nil, true, apperr.New(502, "Bilibili request failed or was blocked by upstream. Try again later.")
	}
	code, data := envelope(response.Body)
	switch code {
	case "0":
		return data, false, nil
	case "":
		return nil, false, apperr.New(502, "Invalid response from Bilibili.")
	case "-404", "62002":
		return nil, false, apperr.New(404, "Bilibili video was not found or is unavailable.")
	case "-101":
		return nil, false, errLogin
	case "-352", "-412", "-509":
		blocked = true
	}
	return nil, blocked, apperr.Newf(502, "Bilibili API rejected the request (code %s).", code)
}

// envelope opens an answer of the API. Without a code it is not one.
func envelope(body []byte) (code json.Number, data any) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber() // IDs keep all their digits.
	var answer any
	if decoder.Decode(&answer) != nil {
		return "", nil
	}
	if _, err := decoder.Token(); err != io.EOF {
		return "", nil
	}
	fields, _ := answer.(object)
	code, _ = as[json.Number](fields["code"])
	return code, fields["data"]
}

type object = map[string]any

// checker remembers whether a value was missing or had another type than
// Bilibili promises. Such an answer is refused as a whole.
type checker struct{ failed bool }

func (c *checker) expect(ok bool) { c.failed = c.failed || !ok }

// as is value as a T. A number that does not fit a double is not one.
func as[T any](value any) (T, bool) {
	if number, ok := value.(json.Number); ok {
		if _, err := number.Float64(); err != nil {
			value = nil
		}
	}
	typed, ok := value.(T)
	return typed, ok
}

// need is the value of key, which must be a T.
func need[T any](c *checker, from object, key string) T {
	value, ok := as[T](from[key])
	c.expect(ok)
	return value
}

// optional is need for a value that may be left out; null is not left out.
func optional[T any](c *checker, from object, key string) (value T) {
	if _, sent := from[key]; sent {
		value = need[T](c, from, key)
	}
	return value
}

// nullable is need for a value that may be left out or null.
func nullable[T any](c *checker, from object, key string) (value T) {
	if from[key] != nil {
		value = need[T](c, from, key)
	}
	return value
}

// inside is need for a value in the object called name, which may be left out
// or null itself.
func inside[T any](c *checker, from object, name, key string) (value T) {
	if inner := nullable[object](c, from, name); inner != nil {
		value = need[T](c, inner, key)
	}
	return value
}

// list is a list whose items must all be a T.
func list[T any](c *checker, items []any) []T {
	typed := make([]T, len(items))
	for i, item := range items {
		value, ok := as[T](item)
		c.expect(ok)
		typed[i] = value
	}
	return typed
}

// float is the value of a number, 0 when it was left out.
func float(number json.Number) float64 {
	value, _ := number.Float64()
	return value
}

// whole reports whether value is an integer of at least least that a double
// holds exactly.
func whole(value, least float64) bool {
	return value == math.Trunc(value) && value >= least && value < 1<<53
}
