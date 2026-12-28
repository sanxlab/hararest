package facebook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/proc"
	"github.com/sanxlab/hararest/go/internal/web"
)

// Covers the helper's own limits (4 s queue + 16 s yt-dlp + reading the page)
// and, with the anonymous attempt before it, still answers within Heroku's 30 s.
const homeTimeout = 22 * time.Second

var (
	errRestricted = apperr.New(403, "Video ini dibatasi umur atau privat di Facebook, jadi tidak bisa diunduh.")
	errNothing    = apperr.New(404, "Tidak ada video atau foto yang bisa diunduh di postingan ini.")
	errHidden     = apperr.New(404, "Video atau foto tidak ditemukan. Postingan ini mungkin hanya bisa dilihat setelah login.")
	errUnreadable = apperr.New(502, "Facebook video could not be retrieved from either extractor.")

	// yt-dlp's wording for videos Facebook only shows to a logged-in (or age-verified) viewer.
	loginRequired = regexp.MustCompile(`(?i)age-restricted|requires authentication|only available for registered users|login required|you must log in`)
	// yt-dlp found no video in the post. For a visitor that proves nothing: a
	// hidden shared post looks the same. For a logged-in viewer it is the answer,
	// unless yt-dlp adds the "without being logged-in" hint (the login has expired).
	noVideo       = regexp.MustCompile(`(?i)No video (?:formats )?found`)
	seenAsVisitor = regexp.MustCompile(`(?i)without being logged-in`)

	insecure = regexp.MustCompile(`(?i)^http:`)
)

// dump is what yt-dlp and the home helper say about a video.
type dump struct {
	Thumbnail string
	Formats   []struct {
		URL, Ext       string
		FormatID       string `json:"format_id"`
		Height         float64
		ACodec, VCodec string
		Filesize       int64
	}
	// Only the home helper adds these.
	Images     []image
	PhotoCount int
}

// decode reads JSON and skips values of an unexpected type.
func decode(data []byte, target any) error {
	err := json.Unmarshal(data, target)
	if _, mismatch := errors.AsType[*json.UnmarshalTypeError](err); mismatch {
		return nil
	}
	return err
}

// askYtDlp looks up a video on this server; no account is involved. Of the link
// it only passes on the number: yt-dlp would also follow one like /l.php?u=...
// to any other site.
func (s *Service) askYtDlp(ctx context.Context, link string) (*media, error) {
	number := videoNumber.FindStringSubmatch(link)
	if number == nil {
		slog.Warn("Facebook yt-dlp fallback skipped", "reason", "not_a_video_link")
		return nil, errUnreadable
	}
	address := "https://www.facebook.com/watch/?v=" + number[1]
	var output proc.Output
	err := s.processes.Do(ctx, func() (err error) {
		output, err = proc.Run(ctx, proc.Command{
			Path: s.ytdlp,
			Args: []string{
				"--ignore-config", "--use-extractors", "facebook.*", "--no-playlist", "--skip-download",
				"--socket-timeout", "15", "--retries", "1", "--dump-single-json", "--", address,
			},
			Timeout: 90 * time.Second, MaxOutput: 10 << 20,
		})
		return err
	})
	var found dump
	if err == nil {
		err = decode(output.Stdout, &found)
	} else if loginRequired.Match(output.Stderr) {
		return s.askHome(ctx, address, errRestricted)
	} else if noVideo.Match(output.Stderr) {
		return s.askHome(ctx, address, errHidden)
	}
	if errors.Is(err, limiter.ErrBusy) {
		return nil, err
	} else if err != nil {
		reason := strings.TrimSpace(string(output.Stderr))
		slog.Warn("Facebook yt-dlp fallback failed", "error", err, "detail", fmt.Sprintf("%.300s", reason[strings.LastIndexByte(reason, '\n')+1:]))
		return nil, errUnreadable
	}
	return s.describe(ctx, found)
}

// askHome repeats a lookup with the logged-in account of the home helper. Its
// cookies never leave the house; only the links come back. The error is
// unresolved when the helper cannot settle what the visitor saw.
func (s *Service) askHome(ctx context.Context, address string, unresolved error) (*media, error) {
	if !s.helper.Configured() {
		return nil, unresolved
	}
	question, _ := web.Encode(struct { // A string always encodes.
		URL string `json:"url"`
	}{insecure.ReplaceAllString(address, "https:")})
	response, err := s.helper.Do(ctx, homehelper.Request{
		Method: http.MethodPost, Path: "/facebook", Body: question, Header: map[string]string{"Content-Type": "application/json"},
		Timeout: homeTimeout, MaxBytes: 1 << 20,
	})
	var reply struct {
		dump
		Error, Detail string
	}
	if err == nil {
		err = decode(response.Body, &reply)
	}
	if err != nil {
		slog.Warn("Facebook home lookup failed", "error", "request_failed") // The error itself names the home server.
		return nil, unresolved
	}
	switch {
	case response.Status == http.StatusOK:
		return s.describe(ctx, reply.dump)
	case response.Status == http.StatusTooManyRequests:
		return nil, limiter.ErrBusy
	case noVideo.MatchString(reply.Detail) && !seenAsVisitor.MatchString(reply.Detail):
		return nil, errNothing
	}
	slog.Warn("Facebook home lookup failed", "status", response.Status, "error", reply.Error, "detail", reply.Detail)
	return nil, unresolved
}

// describe keeps what is complete in one file: formats with only video or only
// audio are not. Whoever asked downloads the files, so they must be on
// Facebook's own media servers.
func (s *Service) describe(ctx context.Context, found dump) (*media, error) {
	result := &media{Thumbnail: found.Thumbnail, Videos: []video{}, Images: []image{}}
	for _, format := range found.Formats {
		known := slices.ContainsFunc(result.Videos, func(other video) bool { return other.URL == format.URL })
		if known || cdnURL(format.URL) == "" || format.Ext != "mp4" || format.ACodec == "none" || format.VCodec == "none" {
			continue
		}
		quality := "sd"
		if strings.Contains(strings.ToLower(format.FormatID), "hd") || format.Height >= 720 {
			quality = "hd"
		}
		result.Videos = append(result.Videos, video{Quality: quality, URL: format.URL, Size: max(format.Filesize, 0)})
	}
	for _, image := range found.Images {
		if cdnURL(image.URL) != "" {
			result.Images = append(result.Images, image)
		}
	}
	if len(result.Videos)+len(result.Images) == 0 {
		return nil, errNothing
	}
	result.PhotoCount = max(len(result.Images), found.PhotoCount)
	s.measure(ctx, result.Videos)
	return result, nil
}

// measure asks for the sizes that are not known yet.
func (s *Service) measure(ctx context.Context, videos []video) {
	var requests sync.WaitGroup
	for i := range videos {
		requests.Go(func() {
			if videos[i].Size == 0 {
				videos[i].Size = s.client.MediaSize(ctx, videos[i].URL)
			}
			videos[i].FSize = netguard.BytesToSize(videos[i].Size)
		})
	}
	requests.Wait()
}
