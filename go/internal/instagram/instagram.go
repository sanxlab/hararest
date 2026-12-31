// Package instagram finds the photos and videos of public Instagram posts.
package instagram

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

const (
	// patience ends a lookup before Heroku cuts the request off, which is after 30 s.
	patience = 28 * time.Second
	// maxWait leaves enough of it for a lookup, which takes about 10 s.
	maxWait = 15 * time.Second
)

// Service answers /api/instagram.
type Service struct {
	client                *netguard.Client
	helper                *homehelper.Helper
	ytdlp, python, script string
	processes             *limiter.Limiter
	turns                 *limiter.Limiter // Lets one lookup run at a time.
}

// New returns a service that runs script with the program python. When that
// finds nothing it asks helper, and then the program ytdlp. The programs stay
// within the limits of processes.
func New(client *netguard.Client, helper *homehelper.Helper, ytdlp, python, script string, processes *limiter.Limiter) *Service {
	script, _ = filepath.Abs(script) // Without a working directory there is no script either.
	return &Service{client: client, helper: helper, ytdlp: ytdlp, python: python, script: script, processes: processes,
		turns: limiter.New(1, 2, maxWait)}
}

// Routes are the endpoints below /api/instagram.
func (s *Service) Routes() []web.Route {
	return []web.Route{{Method: "GET", Path: "/", Handler: s.get}}
}

// post is what can be downloaded from an Instagram post.
type post struct {
	Thumbnail string `json:"thumbnail"`
	Photos    []file `json:"photos"`
	Videos    []file `json:"videos"`
}

type file struct {
	URL   string `json:"url"`
	Size  int64  `json:"size"` // 0 means unknown.
	FSize string `json:"fSize"`
}

func newPost() *post { return &post{Photos: []file{}, Videos: []file{}} }

func (p *post) add(photo bool, link string, size int64) {
	added := file{URL: link, Size: size, FSize: netguard.BytesToSize(size)}
	if !photo {
		p.Videos = append(p.Videos, added)
		return
	}
	if len(p.Photos) == 0 {
		p.Thumbnail = link
	}
	p.Photos = append(p.Photos, added)
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) error {
	address := web.Query(r).Get("url")
	if address == "" {
		return apperr.New(400, "URL is required")
	}
	found, err := s.lookup(r.Context(), address)
	if err != nil {
		return err
	}
	return web.Success(w, r, found)
}

// lookup waits for its turn.
func (s *Service) lookup(ctx context.Context, address string) (found *post, err error) {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	started := false
	err = s.turns.Do(ctx, func() error {
		started = true
		found, err = s.extract(ctx, address)
		return err
	})
	if !started {
		return nil, apperr.New(503, "Instagram sedang sibuk. Coba lagi sebentar.")
	}
	return found, err
}

func (s *Service) extract(ctx context.Context, address string) (*post, error) {
	if links := s.askSnapInsta(ctx, address); len(links) > 0 {
		return s.measure(ctx, links), nil
	}
	page, shared := postPage(address)
	if page == "" {
		return nil, errNotPost
	}
	found, err := s.askHome(ctx, page)
	switch {
	case !errors.Is(err, errNoAnswer):
		return found, err
	case shared: // yt-dlp does not know such links.
		return nil, errFailed
	}
	return s.askYtDlp(ctx, page)
}
