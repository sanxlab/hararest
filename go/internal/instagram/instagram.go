// Package instagram finds the photos and videos of public Instagram posts.
package instagram

import (
	"context"
	"net/http"
	"path/filepath"
	"sync"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// Service answers /api/instagram.
type Service struct {
	client                *netguard.Client
	ytdlp, python, script string
	processes             *limiter.Limiter
	extracting            sync.Mutex // Held by the only extraction that may run at a time.
}

// New returns a service that runs script with the program python, and the
// program ytdlp when that finds nothing, both within the limits of processes.
func New(client *netguard.Client, ytdlp, python, script string, processes *limiter.Limiter) *Service {
	script, _ = filepath.Abs(script) // Without a working directory there is no script either.
	return &Service{client: client, ytdlp: ytdlp, python: python, script: script, processes: processes}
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

func (s *Service) lookup(ctx context.Context, address string) (*post, error) {
	if !s.extracting.TryLock() {
		return nil, apperr.New(503, "Instagram sedang sibuk. Coba lagi sebentar.")
	}
	defer s.extracting.Unlock()
	if links := s.askSnapInsta(ctx, address); len(links) > 0 {
		return s.measure(ctx, links), nil
	}
	return s.askYtDlp(ctx, address)
}
