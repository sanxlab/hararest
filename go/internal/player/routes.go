package player

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/jobs"
	"github.com/sanxlab/hararest/go/internal/web"
)

// Routes are the endpoints below /api/player.
func (s *Service) Routes() []web.Route {
	return []web.Route{{Method: "POST", Path: "/sessions", Handler: s.createSession}}
}

// Pages are the endpoints below /player.
func (s *Service) Pages() []web.Route {
	return []web.Route{{Method: "GET", Path: "/{id}", Handler: s.page}}
}

// fields are the members of the JSON object a client sent, if it sent one.
func fields(r *http.Request) map[string]any {
	var body map[string]any
	_ = json.Unmarshal(web.Body(r), &body)
	return body
}

func (s *Service) createSession(w http.ResponseWriter, r *http.Request) error {
	body := fields(r)
	query, _ := body["query"].(string)
	baseURL, _ := body["baseUrl"].(string)
	ctx, cancel := context.WithTimeout(r.Context(), 9*time.Minute)
	defer cancel()
	song, err := s.prepare(ctx, query, baseURL)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.JSON(w, r, http.StatusCreated, struct {
		Status string `json:"status"`
		Data   card   `json:"data"`
	}{"success", song.card})
}

// CreateJob answers POST /api/player/jobs.
func (s *Service) CreateJob(queue *jobs.Service) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		query, baseURL, err := jobRequest(r)
		if err != nil {
			return err
		}
		job, err := queue.Submit(fmt.Sprintf("player %q %q", query, baseURL), func(ctx context.Context) (jobs.Result, error) {
			song, err := s.prepare(ctx, query, baseURL)
			if err != nil {
				return nil, err
			}
			return jobs.Player{Value: song.card, Dispose: func() { s.remove(song.ID) }}, nil
		}, jobs.WithKey(r.Header.Get("Idempotency-Key")))
		if err != nil {
			return err
		}
		return jobs.Accepted(w, r, jobs.Media, job)
	}
}

func jobRequest(r *http.Request) (query, baseURL string, err error) {
	invalid := apperr.New(400, "Body harus berisi query lagu dan baseUrl opsional.")
	for name, value := range fields(r) {
		text, isText := value.(string)
		switch {
		case isText && name == "query":
			query = strings.TrimSpace(text)
		case isText && name == "baseUrl":
			baseURL = text
		default:
			return "", "", invalid
		}
	}
	if query == "" || web.Length(query) > 500 || web.Length(baseURL) > 2048 {
		return "", "", invalid
	}
	return query, baseURL, nil
}

func (s *Service) page(w http.ResponseWriter, r *http.Request) error {
	header := w.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
	song := s.find(r.PathValue("id"))
	if song == nil {
		return web.Send(w, r, http.StatusGone, "text/plain; charset=utf-8",
			[]byte("Sesi player sudah berakhir atau tidak ditemukan. Jalankan playws lagi."))
	}
	// When the socket fails, the card looks at /health to tell why.
	header.Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; "+
		"connect-src "+socketOrigin(song.server)+" "+song.server+"; media-src blob:; base-uri 'none'; frame-ancestors 'none'")
	return web.Send(w, r, http.StatusOK, "text/html; charset=utf-8", []byte(song.page()))
}
