// Package quote draws chat messages as stickers.
package quote

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/emoji"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

const (
	loadTimeout = 12 * time.Second
	timeout     = 25 * time.Second
	maxLength   = 3_800_000 // Of the encoded picture.
)

type Service struct {
	client *netguard.Client
	assets string
	emojis *emoji.Set
	turns  *limiter.Limiter
}

// New returns the renderer. assets is the directory with emojis.zip and
// pattern.png.
func New(client *netguard.Client, assets string) *Service {
	emojis, err := emoji.Open(filepath.Join(assets, "emojis.zip"))
	if err != nil {
		slog.Error("Quotes have no emoji pictures", "error", err)
		emojis = &emoji.Set{}
	}
	// Drawing uses one core and tens of MB for a moment, so quotes take turns.
	return &Service{client: client, assets: assets, emojis: emojis, turns: limiter.New(1, 8, timeout)}
}

func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Method: "POST", Path: "/", Handler: s.generate},
		{Method: "POST", Path: "/generate", Handler: s.generate},
	}
}

type result struct {
	Image  string `json:"image"`
	Type   string `json:"type"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

func (s *Service) generate(w http.ResponseWriter, r *http.Request) error {
	p, err := parse(web.Body(r))
	if err != nil {
		return err
	}
	picture, err := s.render(r.Context(), p)
	if err != nil {
		return err
	}
	return web.JSON(w, r, http.StatusOK, struct {
		OK     bool    `json:"ok"`
		Result *result `json:"result"`
	}{true, picture})
}

func (s *Service) render(ctx context.Context, p *payload) (*result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := s.load(ctx, p); err != nil {
		return nil, err
	}
	var picture *result
	err := s.turns.Do(ctx, func() (err error) {
		picture, err = s.draw(ctx, p)
		return err
	})
	if err == nil && len(picture.Image) > maxLength {
		err = errors.New("the picture is too large")
	}
	_, refused := errors.AsType[*apperr.Error](err)
	switch {
	case err == nil:
		return picture, nil
	case errors.Is(err, limiter.ErrBusy):
		return nil, apperr.New(503, "Quote renderer is busy. Try again shortly.")
	case errors.Is(err, context.DeadlineExceeded):
		return nil, apperr.New(504, "Quote rendering timed out.")
	case refused:
		return nil, err
	}
	slog.Error("Cannot draw a quote", "error", err)
	return nil, apperr.New(500, "Quote renderer returned an invalid or oversized image.")
}

// load fetches the pictures of all messages.
func (s *Service) load(ctx context.Context, p *payload) error {
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	var group sync.WaitGroup
	failures := make([][2]error, len(p.Messages))
	for i := range p.Messages {
		m := &p.Messages[i]
		group.Go(func() {
			if m.Avatar && m.Photo != "" {
				m.photo, failures[i][0] = s.fetch(ctx, m.Photo)
			}
		})
		group.Go(func() {
			if m.Media != "" {
				m.media, failures[i][1] = s.fetch(ctx, m.Media)
			}
		})
	}
	group.Wait()
	for _, failure := range failures {
		// Without a photo the avatar shows initials, but a refused address is an
		// error of the request.
		if err := failure[0]; err != nil && apperr.Status(err) < 500 {
			return err
		}
		if err := failure[1]; err != nil {
			return unreadable(err)
		}
	}
	return nil
}

func (s *Service) fetch(ctx context.Context, address string) ([]byte, error) {
	response, err := s.client.Page(ctx, netguard.Request{URL: address, Timeout: 8 * time.Second, Header: map[string]string{
		"User-Agent": "Hararest/1.0", "Accept": "image/png,image/jpeg,image/webp,image/gif",
	}}, nil)
	if err != nil {
		return nil, err
	}
	return response.Body, nil
}

// unreadable keeps the errors made for clients and hides the others.
func unreadable(err error) error {
	if refusal, ok := errors.AsType[*apperr.Error](err); ok {
		return refusal
	}
	return apperr.New(502, "Unable to load or render quote images.")
}
