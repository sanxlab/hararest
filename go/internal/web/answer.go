package web

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ISOTime writes a time the way JavaScript does.
func ISOTime(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }

// Success answers {"status":"success","data":…}.
func Success(w http.ResponseWriter, r *http.Request, data any) error {
	return JSON(w, r, http.StatusOK, struct {
		Status string `json:"status"`
		Data   any    `json:"data"`
	}{"success", data})
}

// JSON answers with value.
func JSON(w http.ResponseWriter, r *http.Request, status int, value any) error {
	body, err := Encode(value)
	if err != nil {
		return err
	}
	return Send(w, r, status, "application/json; charset=utf-8", body)
}

// Encode writes value as JSON without escaping HTML characters.
func Encode(value any) ([]byte, error) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(body.Bytes(), []byte("\n")), nil
}

// Send answers with a body held in memory, or with 304 when the client
// already has it.
func Send(w http.ResponseWriter, r *http.Request, status int, contentType string, body []byte) error {
	header := w.Header()
	if header.Get("ETag") == "" {
		header.Set("ETag", entityTag(body))
	}
	reading := r.Method == http.MethodGet || r.Method == http.MethodHead
	if reading && status >= 200 && status <= 299 && known(r, header.Get("ETag")) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	header.Set("Content-Type", contentType)
	header.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body) // A client that left cannot be told.
	return nil
}

// entityTag is the tag Express gives a body.
func entityTag(body []byte) string {
	sum := sha1.Sum(body)
	return `W/"` + strconv.FormatInt(int64(len(body)), 16) + "-" + base64.StdEncoding.EncodeToString(sum[:])[:27] + `"`
}

func known(r *http.Request, tag string) bool {
	if strings.Contains(r.Header.Get("Cache-Control"), "no-cache") {
		return false
	}
	for candidate := range strings.SplitSeq(r.Header.Get("If-None-Match"), ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || (candidate != "" && strings.TrimPrefix(candidate, "W/") == strings.TrimPrefix(tag, "W/")) {
			return true
		}
	}
	return false
}
