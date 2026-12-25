// Package avscan finds where a picture comes from.
package avscan

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/proc"
	"github.com/sanxlab/hararest/go/internal/web"
)

const maxImage = 15 << 20

// Service searches AVScan with a Python program.
type Service struct {
	client         *netguard.Client
	python, script string
	processes      *limiter.Limiter
}

// New returns the service. Its program counts towards the limit of processes.
func New(client *netguard.Client, python, script string, processes *limiter.Limiter) *Service {
	return &Service{client, python, script, processes}
}

// Routes returns the endpoint, which takes an uploaded picture or an address.
func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Method: "GET", Path: "/", Handler: s.search},
		{Method: "POST", Path: "/", Handler: s.search},
	}
}

func (s *Service) search(w http.ResponseWriter, r *http.Request) error {
	image, address := input(r)
	if len(image) == 0 && address == "" {
		return apperr.New(400, "Image file or image URL is required")
	}
	if _, err := os.Stat(s.script); err != nil {
		return apperr.New(500, "AVScan python scraper script not found")
	}
	if len(image) == 0 {
		var err error
		if image, err = s.download(r.Context(), address); err != nil {
			return err
		}
	}
	if len(image) < 50 {
		return apperr.New(400, "Image buffer is too small or invalid")
	}
	results, err := s.run(r.Context(), image)
	if err != nil {
		return err
	}
	return web.Success(w, r, results)
}

// input is the picture, or else its address from the query or the JSON body.
func input(r *http.Request) (image []byte, address string) {
	body := web.Body(r)
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "image/") && len(body) > 0 {
		return body, ""
	}
	if address = strings.TrimSpace(web.Query(r).Get("url")); address == "" {
		var fields map[string]any
		_ = json.Unmarshal(body, &fields)
		address, _ = fields["url"].(string)
	}
	return nil, strings.TrimSpace(address)
}

// download checks every redirect like the first address, because a public
// server may point at a private one.
func (s *Service) download(ctx context.Context, address string) ([]byte, error) {
	for range 4 {
		target, err := s.client.AssertPublic(ctx, address, nil)
		if err != nil {
			return nil, err
		}
		picture, err := s.client.Do(ctx, netguard.Request{
			URL:      address,
			Header:   map[string]string{"User-Agent": "Hararest/1.0", "Accept": "image/png,image/jpeg,image/webp"},
			Timeout:  20 * time.Second,
			MaxBytes: maxImage,
		})
		if err == nil {
			return picture.Body, nil
		}
		answer, _ := errors.AsType[*netguard.StatusError](err)
		if answer == nil || !slices.Contains([]int{301, 302, 303, 307, 308}, answer.Status) {
			return nil, apperr.New(400, "Failed to download image from URL")
		}
		location := answer.Header.Get("Location")
		if location == "" {
			return nil, apperr.New(502, "Image URL redirect has no location")
		}
		if target, err = target.Parse(location); err != nil {
			return nil, err
		}
		address = target.String()
	}
	return nil, apperr.New(400, "Too many image URL redirects")
}

// match is a video as the program describes it.
type match struct {
	VideoCode      string  `json:"video_code"`
	BestSimilarity float64 `json:"best_similarity"`
	BestTimestamp  string  `json:"best_timestamp"`
	BestThumb      string  `json:"best_thumb"`
	Frames         []frame `json:"frames"`
	WatchURLs      struct {
		MissAV string `json:"missav"`
		JavDB  string `json:"javdb"`
		JavBus string `json:"javbus"`
		Direct string `json:"avscan_direct"`
	} `json:"watch_urls"`
}

type frame struct {
	ImageName  any     `json:"image_name"` // AVScan's own value, unchecked.
	Similarity float64 `json:"similarity"`
	Timestamp  string  `json:"timestamp"`
	ThumbURL   string  `json:"thumb_url"`
}

func (s *Service) run(ctx context.Context, image []byte) ([]match, error) {
	file, err := save(image)
	defer os.Remove(file)
	if err != nil {
		return nil, err
	}
	var output proc.Output
	err = s.processes.Do(ctx, func() (err error) {
		output, err = proc.Run(ctx, proc.Command{
			Path: s.python, Args: []string{s.script, file},
			Timeout: time.Minute, MaxOutput: 10 << 20,
		})
		return err
	})
	if errors.Is(err, limiter.ErrBusy) {
		return nil, err
	}
	answer := struct{ Results []match }{[]match{}}
	if err == nil {
		err = json.Unmarshal(output.Stdout, &answer)
	}
	if err != nil {
		return nil, publicError(err)
	}
	return answer.Results, nil
}

// save returns the name of a new temporary file, also when writing it failed.
func save(image []byte) (string, error) {
	file, err := os.CreateTemp("", "avscan-*.img")
	if err != nil {
		return "", err
	}
	_, err = file.Write(image)
	return file.Name(), errors.Join(err, file.Close())
}

// publicError gives clients a fixed message per kind of failure. What the
// program printed can hold paths, tracebacks and raw network errors, so it only
// goes to the log.
func publicError(err error) error {
	detail := err.Error()
	failure, _ := errors.AsType[*proc.Error](err)
	if failure != nil {
		var printed struct{ Message string }
		if json.Unmarshal(failure.Stderr, &printed) != nil {
			printed.Message = strings.TrimSpace(string(failure.Stderr))
		}
		if printed.Message != "" {
			detail = printed.Message
		}
	}
	says := func(text string) bool { return strings.Contains(strings.ToLower(detail), text) }

	reason, status, message := "scraper_failed", 502, "AVScan sedang tidak tersedia. Coba lagi nanti."
	switch {
	case says("rate limit"):
		reason, status, message = "rate_limited", 429, "AVScan sedang membatasi permintaan. Coba lagi nanti."
	case failure != nil && failure.TimedOut, says("timed out"):
		reason, status, message = "timeout", 504, "AVScan tidak merespons tepat waktu. Coba lagi nanti."
	case says("too small or corrupt"), says("invalid image"):
		reason, status, message = "invalid_image", 400, "Gambar tidak valid atau rusak."
	case says("blocked by cloudflare"):
		reason, status, message = "blocked", 502, "AVScan menolak akses sementara. Coba lagi nanti."
	}
	slog.Warn("AVScan scraper failed", "reason", reason, "detail", detail[:min(len(detail), 500)])
	return apperr.New(status, message)
}
