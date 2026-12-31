package instagram

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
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
	errNotPost     = apperr.New(400, "Tautan ini tidak menuju postingan Instagram. Gunakan tautan foto, video, atau reel; profil dan story tidak didukung.")

	photoLink = regexp.MustCompile(`(?i)photo|\.jpe?g|\.png|\.webp`)
	postPath  = regexp.MustCompile(`^(?:/[A-Za-z0-9_.]+)?(/(?:p|reel|reels|tv)/[A-Za-z0-9_-]+/?)$`)
	sharePath = regexp.MustCompile(`^/share(?:/(?:p|reel|reels|tv))?/[A-Za-z0-9_-]+/?$`)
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

// postPage is the address of the post that a link points at, or "". A link can
// name the author before the post. The share button gives another kind of link:
// it has a code of its own, and only Instagram knows the post behind it.
func postPage(address string) (page string, shared bool) {
	link, err := netguard.ParseURL(address)
	if err != nil {
		return "", false
	}
	path := link.EscapedPath()
	if shared = sharePath.MatchString(path); !shared {
		post := postPath.FindStringSubmatch(path)
		if post == nil {
			return "", false
		}
		path = post[1]
	}
	return "https://www.instagram.com" + path, shared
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
	Formats   []version
	Thumbnail string
}

type version struct {
	URL, Ext, Protocol, Container, VCodec, ACodec string
	Width, Height                                 float64
	Filesize                                      int64
}

// single says whether the version is one file that shows something: no stream.
func (v version) single() bool {
	return httpLink.MatchString(v.URL) && slices.Contains([]string{"mp4", "jpg", "jpeg", "png", "webp"}, v.Ext) &&
		slices.Contains([]string{"", "http", "https"}, v.Protocol) && !strings.HasSuffix(v.Container, "_dash") &&
		(v.Ext != "mp4" || v.VCodec != "none")
}

// silent says that the version has no sound. That can be all there is, because
// some videos never had any.
func (v version) silent() bool { return v.Ext == "mp4" && v.ACodec == "none" }

// best is the largest single file, with sound if possible. Without one it has no
// URL. What has no versions at all is a photo, and its thumbnail the full size.
func (e entry) best() (best version) {
	if e.URL == "" && len(e.Formats) == 0 {
		return version{URL: e.Thumbnail, Ext: "jpg"}
	}
	for _, candidate := range append([]version{e.version}, e.Formats...) {
		larger := candidate.Width*candidate.Height > best.Width*best.Height
		if candidate.single() && (best.URL == "" || best.silent() && !candidate.silent() || best.silent() == candidate.silent() && larger) {
			best = candidate
		}
	}
	return best
}

// gather makes a post of entries. check refuses links that nobody should open.
func gather(entries []entry, check func(link string) error) (*post, error) {
	if len(entries) > 20 {
		return nil, errFailed
	}
	found := newPost()
	for _, item := range entries {
		best := item.best()
		if best.URL == "" {
			continue
		}
		if check(best.URL) != nil {
			return nil, errFailed
		}
		found.add(best.Ext != "mp4", best.URL, max(best.Filesize, 0))
	}
	if len(found.Photos)+len(found.Videos) == 0 {
		return nil, errUnavailable
	}
	return found, nil
}

// askYtDlp reads public metadata only: no cookies, login or private downloader.
func (s *Service) askYtDlp(ctx context.Context, page string) (*post, error) {
	output, err := s.run(ctx, s.ytdlp,
		"--ignore-config", "--skip-download", "--dump-single-json", "--no-playlist", "--socket-timeout", "5", "--retries", "0",
		"--no-warnings", "--", page,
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
	case err != nil || decode(output.Stdout, &info) != nil:
		return nil, errFailed
	}
	if info.Entries == nil {
		info.Entries = []entry{info.entry}
	}
	return gather(info.Entries, func(link string) error {
		_, err := s.client.AssertPublic(ctx, link, nil)
		return err
	})
}
