// Package apperr holds failures whose message may be shown to the client.
package apperr

import (
	"errors"
	"fmt"
	"net/http"
)

// Error is a failure with an HTTP status. Any other error is internal: the
// client only learns that something went wrong.
type Error struct {
	Status  int
	Message string
	generic bool
}

func New(status int, message string) *Error {
	return &Error{Status: status, Message: message}
}

func Newf(status int, format string, args ...any) *Error {
	return New(status, fmt.Sprintf(format, args...))
}

// HTTP is a failure described by the standard text of its status.
func HTTP(status int) *Error {
	return &Error{Status: status, Message: statusText(status), generic: true}
}

func (e *Error) Error() string { return e.Message }

// Status is the HTTP status of err, or 500 when it is an internal failure.
func Status(err error) int {
	if own, ok := errors.AsType[*Error](err); ok && own.Status >= 400 && own.Status <= 599 {
		return own.Status
	}
	return http.StatusInternalServerError
}

// PublicMessage keeps intentional messages and hides internal details.
func PublicMessage(err error) string {
	status := Status(err)
	if own, ok := errors.AsType[*Error](err); ok && status != http.StatusInternalServerError && !own.generic {
		return own.Message
	}
	return statusText(status)
}

func statusText(status int) string {
	switch status {
	case http.StatusRequestEntityTooLarge:
		return "Payload Too Large" // Its current name; net/http keeps the older one.
	case http.StatusRequestedRangeNotSatisfiable:
		return "Range Not Satisfiable"
	}
	if text := http.StatusText(status); text != "" {
		return text
	}
	return "Request failed."
}
