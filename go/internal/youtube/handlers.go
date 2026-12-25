package youtube

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/jobs"
	"github.com/sanxlab/hararest/go/internal/web"
)

var qualityFormat = regexp.MustCompile(`^[1-9]\d{1,3}p?$`)

// Routes are the endpoints below /api/youtube.
func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Method: "GET", Path: "/search", Handler: s.answerSearch},
		{Method: "GET", Path: "/info", Handler: withURL(func(w http.ResponseWriter, r *http.Request, url string) error {
			info, err := s.Info(r.Context(), url)
			if err != nil {
				return err
			}
			return web.Success(w, r, info)
		})},
		{Method: "GET", Path: "/post", Handler: withURL(func(w http.ResponseWriter, r *http.Request, url string) error {
			post, err := s.post(r.Context(), url)
			if err != nil {
				return err
			}
			return web.Success(w, r, post)
		})},
		{Method: "GET", Path: "/video", Handler: withURL(func(w http.ResponseWriter, r *http.Request, url string) error {
			quality := web.Query(r).Get("quality")
			if quality != "" && !qualityFormat.MatchString(quality) {
				return apperr.New(400, "Quality must be a resolution such as 360p or 720p.")
			}
			return send(w, r, "video/mp4", func(ctx context.Context) (string, error) {
				return s.DownloadVideo(ctx, url, quality, Download{})
			})
		})},
		{Method: "GET", Path: "/audio", Handler: withURL(func(w http.ResponseWriter, r *http.Request, url string) error {
			return send(w, r, "audio/mpeg", func(ctx context.Context) (string, error) {
				return s.DownloadAudio(ctx, url, Download{})
			})
		})},
	}
}

func withURL(next func(w http.ResponseWriter, r *http.Request, url string) error) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		url := web.Query(r).Get("url")
		if url == "" {
			return apperr.New(400, "URL is required")
		}
		return next(w, r, url)
	}
}

func (s *Service) answerSearch(w http.ResponseWriter, r *http.Request) error {
	parameters := web.Query(r)
	query := parameters.Get("q")
	if query == "" {
		return apperr.New(400, "Search query (q) is required")
	}
	limit, err := parameters.Integer("limit", 5, 10)
	if err != nil {
		return err
	}
	results, err := s.Search(r.Context(), query, limit)
	if err != nil {
		return err
	}
	return web.Success(w, r, results)
}

// send answers with the file that download makes and removes it afterwards.
func send(w http.ResponseWriter, r *http.Request, mimeType string, download func(context.Context) (string, error)) error {
	ctx, cancel := context.WithTimeout(r.Context(), 9*time.Minute)
	defer cancel()
	file, err := download(ctx)
	if err != nil {
		if r.Context().Err() != nil {
			return nil // Nobody is left to read the answer.
		}
		return err
	}
	defer func() {
		if err := os.Remove(file); err != nil {
			slog.Warn("Failed to clean up downloaded file", "error", err)
		}
	}()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
	w.Header().Set("Cache-Control", "public, max-age=0")
	err = jobs.SendFile(w, r, file, mimeType, filepath.Base(file))
	if r.Context().Err() != nil {
		slog.Warn("Download request aborted before the file was fully sent")
	}
	return err
}
