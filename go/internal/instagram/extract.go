package instagram

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/proc"
)

var (
	errUnavailable = apperr.New(404, "Media Instagram tidak tersedia untuk akses publik.")
	errFailed      = apperr.New(502, "Gagal mengambil media Instagram. Coba lagi sebentar.")

	photoLink = regexp.MustCompile(`(?i)photo|\.jpe?g|\.png|\.webp`)
	postPath  = regexp.MustCompile(`^/(?:p|reel|reels|tv)/[A-Za-z0-9_-]+/?$`)
	httpLink  = regexp.MustCompile(`^https?://`)
	// yt-dlp's wording for posts that not everyone can see.
	restricted = regexp.MustCompile(`(?i)private|login required|not available to everyone|can't be seen by certain audiences|content isn't available`)
)

func (s *Service) run(ctx context.Context, program string, arguments ...string) (proc.Output, error) {
	var output proc.Output
	err := s.processes.Do(ctx, func() (err error) {
		output, err = proc.Run(ctx, proc.Command{Path: program, Args: arguments, Timeout: 12 * time.Second, MaxOutput: 4 << 20})
		return err
	})
	return output, err
}

// decode reads JSON and skips values of an unexpected type.
func decode(data []byte, target any) error {
	err := json.Unmarshal(data, target)
	if _, mismatch := errors.AsType[*json.UnmarshalTypeError](err); mismatch {
		return nil
	}
	return err
}

type link struct{ URL, Text, Title string }

// askSnapInsta runs the script that asks a public downloader. It has no links
// when that fails, whatever the reason.
func (s *Service) askSnapInsta(ctx context.Context, address string) []link {
	if _, err := os.Stat(s.script); err != nil {
		return nil
	}
	output, err := s.run(ctx, s.python, s.script, address)
	var found struct {
		Status string
		Links  []link `json:"media_links"`
	}
	if err != nil || decode(output.Stdout, &found) != nil || found.Status != "ok" {
		return nil
	}
	return slices.DeleteFunc(found.Links, func(link link) bool { return link.URL == "" })
}

// measure makes a post of links, whose sizes only their servers know.
func (s *Service) measure(ctx context.Context, links []link) *post {
	sizes := make([]int64, len(links))
	var requests sync.WaitGroup
	for i, link := range links {
		requests.Go(func() { sizes[i] = s.client.MediaSize(ctx, link.URL) })
	}
	requests.Wait()
	found := newPost()
	for i, link := range links {
		found.add(photoLink.MatchString(link.Text+" "+link.Title+" "+link.URL), link.URL, sizes[i])
	}
	return found
}

// entry is a post, or one photo or video of an album.
type entry struct {
	version
	Formats []version
}

type version struct {
	URL, Ext, Protocol, VCodec, ACodec string
	Width, Height                      float64
	Filesize                           int64
}

// complete says whether the version is a single file with everything in it: no
// stream, and no video without its sound.
func (v version) complete() bool {
	return httpLink.MatchString(v.URL) && slices.Contains([]string{"mp4", "jpg", "jpeg", "png", "webp"}, v.Ext) &&
		slices.Contains([]string{"", "http", "https"}, v.Protocol) &&
		(v.Ext != "mp4" || (v.VCodec != "none" && v.ACodec != "none"))
}

// best is the largest complete version. Without one it has no URL.
func (e entry) best() (best version) {
	for _, candidate := range append([]version{e.version}, e.Formats...) {
		if candidate.complete() && (best.URL == "" || candidate.Width*candidate.Height > best.Width*best.Height) {
			best = candidate
		}
	}
	return best
}

// askYtDlp reads public metadata only: no cookies, login or private downloader.
func (s *Service) askYtDlp(ctx context.Context, address string) (*post, error) {
	link, err := netguard.ParseURL(address)
	if err != nil || !postPath.MatchString(link.EscapedPath()) {
		return nil, errUnavailable
	}
	output, err := s.run(ctx, s.ytdlp,
		"--ignore-config", "--skip-download", "--dump-single-json", "--no-playlist", "--socket-timeout", "5", "--retries", "0",
		"--no-warnings", "--", "https://www.instagram.com"+link.EscapedPath(),
	)
	var info struct {
		entry
		Entries []entry
	}
	switch {
	case errors.Is(err, limiter.ErrBusy):
		return nil, err
	case err != nil && restricted.Match(output.Stderr):
		return nil, errUnavailable
	case err != nil || decode(output.Stdout, &info) != nil || len(info.Entries) > 20:
		return nil, errFailed
	}
	if info.Entries == nil {
		info.Entries = []entry{info.entry}
	}
	found := newPost()
	for _, item := range info.Entries {
		best := item.best()
		if best.URL == "" {
			continue
		}
		if _, err := s.client.AssertPublic(ctx, best.URL, nil); err != nil {
			return nil, errFailed
		}
		found.add(best.Ext != "mp4", best.URL, max(best.Filesize, 0))
	}
	if len(found.Photos)+len(found.Videos) == 0 {
		return nil, errUnavailable
	}
	return found, nil
}
