// Package facebook reads Facebook videos and posts.
package facebook

import (
	"context"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// Service answers /api/facebook.
type Service struct {
	client    *netguard.Client
	helper    *homehelper.Helper
	ytdlp     string
	processes *limiter.Limiter
}

// New returns a service that runs the program ytdlp within the limits of
// processes and asks helper for what only a logged-in viewer sees.
func New(client *netguard.Client, helper *homehelper.Helper, ytdlp string, processes *limiter.Limiter) *Service {
	return &Service{client: client, helper: helper, ytdlp: ytdlp, processes: processes}
}

// Routes are the endpoints below /api/facebook.
func (s *Service) Routes() []web.Route {
	return []web.Route{{Method: "GET", Path: "/", Handler: s.get}}
}

// media is what can be downloaded from a video or post.
type media struct {
	Thumbnail string  `json:"thumbnail"`
	Videos    []video `json:"videos"`
	Images    []image `json:"images"`
	// Photos in the post; higher than the number of images when some could not be read.
	PhotoCount int `json:"photoCount"`
}

type video struct {
	Quality string `json:"quality"`
	URL     string `json:"url"`
	Size    int64  `json:"size"`
	FSize   string `json:"fSize"`
}

type image struct {
	URL    string  `json:"url"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) error {
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed) // A lookup costs too much to throw its answer away.
		return nil
	}
	address := web.Query(r).Get("url")
	if address == "" {
		return apperr.New(400, "URL is required")
	}
	found, err := s.lookup(r.Context(), strings.TrimSpace(address))
	if err != nil {
		return err
	}
	return web.Success(w, r, found)
}

// A link to one video, by its path or its v parameter.
var videoLink = regexp.MustCompile(`/(?:reel|videos)/|[?&]v=\d`)

func (s *Service) lookup(ctx context.Context, link string) (*media, error) {
	// yt-dlp finds another host than ParseURL in some texts, so it only gets the
	// form that was checked.
	target, err := netguard.ParseURL(link)
	if err != nil {
		return nil, err
	}
	address := target.String()
	current := page{address: address}
	// From a data center Facebook often answers a share link with its login page,
	// so there can be a second page to open.
	for range 2 {
		opened, err := s.open(ctx, current.address)
		if err != nil {
			slog.Warn("Could not open the Facebook page", "error", err)
			break
		}
		settled := len(opened.html) > 0 || opened.address == current.address
		if current = opened; settled {
			break
		}
	}
	// A redirect can lose the number of a removed or restricted reel; keep such links as given.
	if videoLink.MatchString(address) {
		current.address = address
	}
	if isPost(current.address) {
		return s.post(ctx, current)
	}
	// Public reels and videos embed complete MP4 links in the page itself.
	videos := pageVideos(current.html)
	if len(videos) == 0 {
		slog.Warn("Facebook page extractor failed; trying yt-dlp", "error", "No downloadable Facebook video found.")
		return s.askYtDlp(ctx, current.address)
	}
	s.measure(ctx, videos)
	return &media{Thumbnail: thumbnail(current.html), Videos: videos, Images: []image{}}, nil
}

// post reads the public page of a post or photo, and asks the home helper only
// for what a visitor cannot see. Whatever was readable is still returned when
// the helper cannot add to it.
func (s *Service) post(ctx context.Context, current page) (*media, error) {
	post := readPost(current)
	if post.photoPage != "" {
		full, err := s.open(ctx, post.photoPage)
		if err != nil {
			slog.Warn("Facebook photo page failed; keeping the small photo", "error", err)
		} else if images := readPost(page{post.photoPage, full.html}).Images; len(images) > 0 && images[0].Width >= post.Images[0].Width {
			post.Images, post.complete = images, true
		}
	}
	if !post.complete {
		found, err := s.askHome(ctx, current.address, errHidden)
		if err == nil || len(post.Videos)+len(post.Images) == 0 {
			return found, err
		}
	}
	post.Thumbnail = thumbnail(current.html)
	if len(post.Images) > 0 {
		post.Thumbnail = post.Images[0].URL
	}
	s.measure(ctx, post.Videos)
	return &post.media, nil
}
