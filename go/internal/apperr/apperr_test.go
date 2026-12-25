package apperr

import (
	"errors"
	"fmt"
	"testing"
)

func TestPublicMessageHidesInternalFailures(t *testing.T) {
	for name, tt := range map[string]struct {
		err     error
		status  int
		message string
	}{
		"plain error":           {errors.New("ENOENT /private/runtime/cookies.txt"), 500, "Internal Server Error"},
		"own error with 500":    {New(500, "Command failed: --password=secret-value"), 500, "Internal Server Error"},
		"validation error":      {New(400, "URL is required."), 400, "URL is required."},
		"wrapped own error":     {fmt.Errorf("while loading: %w", New(503, "Penuh.")), 503, "Penuh."},
		"status without a text": {HTTP(413), 413, "Payload Too Large"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Status(tt.err); got != tt.status {
				t.Errorf("Status() = %d, want %d", got, tt.status)
			}
			if got := PublicMessage(tt.err); got != tt.message {
				t.Errorf("PublicMessage() = %q, want %q", got, tt.message)
			}
		})
	}
}
