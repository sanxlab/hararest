package googlelens

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/proc"
)

var verification = regexp.MustCompile(`(?i)captcha|verifikasi|sorry`)

// browse searches with a program that controls a browser on this machine.
func (s *Service) browse(ctx context.Context, picture []byte, mode string) (json.RawMessage, error) {
	folder, err := os.MkdirTemp("", "hararest-lens-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := os.RemoveAll(folder); err != nil {
			slog.Warn("Failed to clean up Google Lens temporary image", "error", err)
		}
	}()
	file := filepath.Join(folder, "image.jpg")
	if err := os.WriteFile(file, picture, 0o600); err != nil {
		return nil, err
	}
	var environment []string
	if s.settings.ProfileDirectory != "" {
		environment = append(environment, "GOOGLE_LENS_PROFILE_DIR="+s.settings.ProfileDirectory)
	}
	if s.settings.ChromePath != "" {
		environment = append(environment, "GOOGLE_LENS_CHROMIUM="+s.settings.ChromePath)
	}
	output, err := proc.Run(ctx, proc.Command{
		Path: s.settings.Python, Args: []string{s.settings.Script, file, "--mode", mode},
		Env: environment, Timeout: s.patience, MaxOutput: maxAnswer,
	})
	if err != nil {
		return nil, browserError(ctx, err)
	}
	if !complete(output.Stdout, mode) {
		slog.Error("Invalid Google Lens scraper response")
		return nil, apperr.New(502, "Google Lens returned an invalid response.")
	}
	return output.Stdout, nil
}

func browserError(ctx context.Context, err error) error {
	failure, _ := errors.AsType[*proc.Error](err)
	switch {
	case ctx.Err() != nil:
		return apperr.New(504, "Google Lens search timed out. Try again later.")
	case errors.Is(err, proc.ErrTooMuchOutput):
		return apperr.New(502, "Google Lens response exceeded the size limit.")
	case failure == nil || failure.Missing:
		slog.Error("Google Lens browser process failed", "error", err)
		return apperr.New(503, "Google Lens browser is unavailable.")
	}
	printed := failure.Stderr[max(0, len(failure.Stderr)-4096):]
	slog.Warn("Google Lens search failed", "error", err, "stderr", string(printed))
	if verification.Match(printed) {
		return apperr.New(503, "Google Lens meminta verifikasi tambahan. Coba lagi nanti.")
	}
	return apperr.New(502, "Google Lens is temporarily unavailable.")
}
