package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

// Params are the query parameters of a request in their original order.
type Params []struct{ Name, Value string }

// Query reads the parameters like Node does: a broken escape stays as it is
// instead of failing the request.
func Query(r *http.Request) Params {
	var params Params
	for part := range strings.SplitSeq(r.URL.RawQuery, "&") {
		if part == "" {
			continue
		}
		name, value, _ := strings.Cut(part, "=")
		params = append(params, struct{ Name, Value string }{unescape(name), unescape(value)})
	}
	return params
}

func unescape(text string) string {
	if !strings.ContainsAny(text, "%+") {
		return text
	}
	plain := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		switch {
		case text[i] == '+':
			plain = append(plain, ' ')
			continue
		case text[i] == '%' && i+2 < len(text):
			if value, err := strconv.ParseUint(text[i+1:i+3], 16, 8); err == nil {
				plain = append(plain, byte(value))
				i += 2
				continue
			}
		}
		plain = append(plain, text[i])
	}
	return strings.ToValidUTF8(string(plain), "\uFFFD")
}

// Has reports whether the parameter was sent, even without a value.
func (p Params) Has(name string) bool {
	return slices.ContainsFunc(p, func(param struct{ Name, Value string }) bool { return param.Name == name })
}

// Get is the value of a parameter, or "" when it was not sent.
func (p Params) Get(name string) string {
	for _, param := range p {
		if param.Name == name {
			return param.Value
		}
	}
	return ""
}

// Integer reads a whole number from 1 to max, or fallback when it was not sent.
func (p Params) Integer(name string, fallback, max int) (int, error) {
	if !p.Has(name) {
		return fallback, nil
	}
	value, err := strconv.ParseUint(p.Get(name), 10, 53)
	if err != nil || value < 1 || value > uint64(max) {
		return 0, apperr.Newf(400, "Parameter %q must be an integer between 1 and %d.", name, max)
	}
	return int(value), nil
}

// ValidateQuery refuses repeated and blank parameters.
func ValidateQuery(next Handler) Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		params := Query(r)
		for _, param := range params {
			repeated := 0
			for _, other := range params {
				if other.Name == param.Name {
					repeated++
				}
			}
			// Older bot clients send quality= for audio and for default video quality.
			optional := param.Name == "quality" && param.Value == "" &&
				(r.URL.Path == "/api/youtube/audio" || r.URL.Path == "/api/youtube/video")
			if repeated > 1 || (strings.TrimSpace(param.Value) == "" && !optional) {
				return apperr.Newf(400, `Parameter "%s" must be a non-empty string.`, param.Name)
			}
		}
		return next(w, r)
	}
}

// PublicURL checks the url parameter, when there is one: it must be a public
// address on one of hosts or their subdomains.
func PublicURL(client *netguard.Client, hosts ...string) Middleware {
	return func(next Handler) Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if params := Query(r); params.Has("url") {
				if _, err := client.AssertPublic(r.Context(), params.Get("url"), hosts); err != nil {
					return err
				}
			}
			return next(w, r)
		}
	}
}

// Length counts UTF-16 units like JavaScript: the limits on texts were set
// that way.
func Length(text string) int {
	length := 0
	for _, char := range text {
		length += max(utf16.RuneLen(char), 1)
	}
	return length
}

type bodyKey struct{}

// Body is what JSONBody or ImageBody read; nil when the request had no body
// of the type they accept.
func Body(r *http.Request) []byte {
	body, _ := r.Context().Value(bodyKey{}).([]byte)
	return body
}

// JSONBody reads a JSON object or array of at most 100 KB.
func JSONBody(next Handler) Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		if !hasType(r, "application/json") {
			return next(w, r)
		}
		body, err := readBody(w, r, 100<<10)
		if err != nil {
			return err
		}
		if len(body) == 0 {
			body = []byte("{}")
		}
		// The parser's own message could repeat what the client sent.
		if start := bytes.TrimLeft(body, " \t\r\n"); len(start) == 0 || (start[0] != '{' && start[0] != '[') || !json.Valid(body) {
			return apperr.HTTP(400)
		}
		return next(w, r.WithContext(context.WithValue(r.Context(), bodyKey{}, body)))
	}
}

// ImageBody reads a JPEG, PNG or WebP upload of at most limit bytes.
func ImageBody(limit int64) Middleware {
	return func(next Handler) Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if !hasType(r, "image/jpeg", "image/png", "image/webp") {
				return next(w, r)
			}
			body, err := readBody(w, r, limit)
			if err != nil {
				return err
			}
			return next(w, r.WithContext(context.WithValue(r.Context(), bodyKey{}, body)))
		}
	}
}

func hasType(r *http.Request, types ...string) bool {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && slices.Contains(types, kind)
}

func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	if encoding := r.Header.Get("Content-Encoding"); encoding != "" && encoding != "identity" {
		return nil, apperr.HTTP(415)
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		return nil, apperr.HTTP(413)
	} else if err != nil {
		return nil, apperr.HTTP(400)
	}
	return body, nil
}
