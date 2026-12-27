package youtube

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/proc"
)

// run starts yt-dlp, with cookies when there are any. A failure that other
// cookies may solve gets one more try.
func (s *Service) run(ctx context.Context, arguments ...string) (proc.Output, error) {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return proc.Output{}, apperr.New(503, "YouTube extractor is busy. Try again shortly.")
	}
	withCookies := usable(s.settings.CookiePath)
	output, err := s.execute(ctx, withCookies, arguments)
	if err == nil || ctx.Err() != nil {
		return output, err
	}
	forbidden := saysForbidden.Match(output.Stdout) || saysForbidden.Match(output.Stderr)
	reason, _ := diagnose(ctx, err)
	switch {
	// A fresh cookie from the home helper may clear a bot check.
	case (forbidden || reason == needsVerification) && s.cookies.refresh():
		slog.Warn("yt-dlp needed verification; retrying once with refreshed home helper cookies.")
		return s.execute(ctx, true, arguments)
	case forbidden && withCookies:
		slog.Warn("yt-dlp returned HTTP 403 with cookies; retrying once without cookies.")
		return s.execute(ctx, false, arguments)
	}
	return output, err
}

func usable(cookies string) bool {
	info, err := os.Stat(cookies)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func (s *Service) execute(ctx context.Context, withCookies bool, arguments []string) (proc.Output, error) {
	var options []string
	if withCookies {
		options = append(options, "--cookies", s.settings.CookiePath)
	}
	if s.settings.POTProviderURL != "" {
		options = append(options, "--extractor-args", "youtubepot-bgutilhttp:base_url="+s.settings.POTProviderURL)
	}
	// Give up on a dead media connection in about a minute instead of yt-dlp's
	// default of ten 20-second retries per file.
	options = append(options, "--js-runtimes", "node", "--socket-timeout", "15", "--retries", "2", "--fragment-retries", "2")
	options = append(options, "--use-extractors", "youtube.*") // Without this, yt-dlp reads any other site too.
	output, err := proc.Run(ctx, proc.Command{
		Path: s.settings.Path, Args: append(options, arguments...), Timeout: 9 * time.Minute, MaxOutput: 8 << 20,
	})
	if err == nil && withCookies {
		s.cookies.changed() // yt-dlp writes rotated cookies back into the file.
	}
	return output, err
}
