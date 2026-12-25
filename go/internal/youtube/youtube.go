// Package youtube finds and downloads YouTube videos, songs, posts and lyrics.
package youtube

import (
	"context"
	"time"

	"github.com/sanxlab/hararest/go/internal/config"
	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

// Options are what the module needs from the rest of the server.
type Options struct {
	Settings     config.YouTube
	Python       string // Runs LyricsScript.
	LyricsScript string
	Client       *netguard.Client
	Helper       *homehelper.Helper
	// Restart asks for a fresh process when downloads keep stalling.
	Restart func()
}

// Service does the YouTube work of the whole server, so that its routes, the
// background jobs and the player share one limit on running processes.
type Service struct {
	settings config.YouTube
	client   *netguard.Client
	slots    chan struct{} // Holds one item per running yt-dlp.
	cookies  *cookieSync
	stalls   *stallGuard
	lyrics   *lyricsFinder
}

// New makes the service. Its background work begins with Start.
func New(options Options) *Service {
	return &Service{
		settings: options.Settings,
		client:   options.Client,
		slots:    make(chan struct{}, options.Settings.Concurrency),
		cookies:  newCookieSync(options.Settings.CookiePath, options.Helper),
		stalls:   &stallGuard{threshold: options.Settings.StallRestartAfter, started: time.Now(), restart: options.Restart},
		lyrics:   newLyricsFinder(options),
	}
}

// Start keeps the cookies in step with the home server until Close.
func (s *Service) Start() { s.cookies.start() }

// Close saves cookies that changed lately.
func (s *Service) Close(ctx context.Context) { s.cookies.close(ctx) }
