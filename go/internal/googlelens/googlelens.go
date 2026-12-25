// Package googlelens searches the web by picture with Google Lens.
package googlelens

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/config"
	"github.com/sanxlab/hararest/go/internal/jobs"
	"github.com/sanxlab/hararest/go/internal/web"
)

const maxAnswer = 2 << 20

// Service searches on a remote worker or, outside production, with a browser
// on this machine.
type Service struct {
	settings   config.Lens
	production bool
	queue      *jobs.Service
	client     *http.Client
	patience   time.Duration // How long one search may take.
}

// New returns the service, which searches in jobs of queue.
func New(settings config.Lens, production bool, queue *jobs.Service) *Service {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("the worker redirects")
	}}
	patience := 90 * time.Second
	if settings.WorkerURL != "" {
		// Another server may be using the worker's only browser, so there is
		// time for its search as well.
		patience = 3 * time.Minute
	}
	return &Service{settings, production, queue, client, patience}
}

// Routes returns the endpoint, which takes an uploaded picture.
func (s *Service) Routes() []web.Route {
	return []web.Route{{Method: "POST", Path: "/", Handler: s.submit}}
}

func (s *Service) submit(w http.ResponseWriter, r *http.Request) error {
	kind, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "image/jpeg", "image/png", "image/webp":
	default:
		return apperr.New(415, "Content-Type must be image/jpeg, image/png, or image/webp.")
	}
	upload := web.Body(r)
	if len(upload) == 0 {
		return apperr.New(400, "Image request body is required.")
	}
	mode := "visual"
	if query := web.Query(r); query.Has("mode") {
		mode = query.Get("mode")
	}
	if mode != "ai" && mode != "visual" {
		return apperr.New(400, "mode must be either ai or visual.")
	}
	fingerprint := sha256.New()
	fingerprint.Write([]byte(mode + "\x00"))
	fingerprint.Write(upload)
	job, err := s.queue.Submit(hex.EncodeToString(fingerprint.Sum(nil)), func(ctx context.Context) (jobs.Result, error) {
		result, err := s.search(ctx, upload, mode)
		return jobs.Data{Value: result}, err
	}, jobs.InLane(jobs.Lens), jobs.WithKey(r.Header.Get("Idempotency-Key")))
	if err != nil {
		return err
	}
	return jobs.Accepted(w, r, jobs.Lens, job)
}

// search relies on the Lens lane to run one search at a time: the browser has a
// single profile.
func (s *Service) search(ctx context.Context, upload []byte, mode string) (json.RawMessage, error) {
	picture, err := prepare(upload)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.patience)
	defer cancel()
	switch {
	case s.settings.WorkerURL != "":
		return s.askWorker(ctx, picture, mode)
	case s.production:
		return nil, apperr.New(503, "Google Lens worker is not configured.")
	}
	return s.browse(ctx, picture, mode)
}

// complete tells whether a result has the lists that clients rely on. What else
// it holds is passed on as it is.
func complete(result []byte, mode string) bool {
	var shape struct {
		Mode                                       string
		VisualMatches, ImagesOnPage, ExternalLinks []json.RawMessage
	}
	return json.Unmarshal(result, &shape) == nil && shape.Mode == mode &&
		shape.VisualMatches != nil && shape.ImagesOnPage != nil && shape.ExternalLinks != nil
}
