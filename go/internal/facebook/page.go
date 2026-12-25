package facebook

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/netguard"
)

// A post can need two or three pages before the helper is asked.
const pageTimeout = 8 * time.Second

var hosts = []string{"facebook.com", "fb.watch", "fb.gg"}

// page is a page as a visitor sees it. It has no html when it could not be read.
type page struct {
	address string
	html    []byte
}

var loginPath = regexp.MustCompile(`(?i)^/login(?:\.php)?/?$`)

// open reads a page and finds the address it really stands for. Facebook sends
// data-center visitors to its login page, which keeps the address they asked
// for in next and says nothing about the post behind it.
func (s *Service) open(ctx context.Context, address string) (page, error) {
	target, err := netguard.ParseURL(address)
	if err != nil {
		return page{}, err
	}
	response, err := s.client.Page(ctx, netguard.Request{
		URL: target.String(), Timeout: pageTimeout,
		Header: map[string]string{"User-Agent": "Mozilla/5.0", "Accept": "text/html,application/xhtml+xml"},
	}, hosts)
	if err != nil {
		return page{}, err
	}
	next := response.URL.Query().Get("next")
	if next == "" || !loginPath.MatchString(response.URL.EscapedPath()) {
		return page{response.URL.String(), response.Body}, nil
	}
	target, err = netguard.ParseURL(next)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || !netguard.AllowedHost(target.Hostname(), hosts) {
		return page{}, errors.New("the login page does not lead back to Facebook")
	}
	return page{address: target.String()}, nil
}

// cdnURL is a link to Facebook's own media servers, or "" for anything else.
func cdnURL(value any) string {
	text, _ := value.(string)
	address, err := netguard.ParseURL(text)
	if err != nil || address.Scheme != "https" || !strings.HasSuffix(address.Hostname(), ".fbcdn.net") {
		return ""
	}
	return address.String()
}

// versions are the fields that link to a complete (audio and video) MP4 file,
// the best one first.
var versions = []struct {
	quality, field string
	link           *regexp.Regexp // The first link in the page, as a JSON string.
}{
	{"hd", "browser_native_hd_url", regexp.MustCompile(`"browser_native_hd_url":("(?:[^"\\]|\\.)*")`)},
	{"sd", "browser_native_sd_url", regexp.MustCompile(`"browser_native_sd_url":("(?:[^"\\]|\\.)*")`)},
}

// pageVideos finds the video in the page of a public reel or video.
func pageVideos(html []byte) []video {
	var videos []video
	for _, version := range versions {
		match := version.link.FindSubmatch(html)
		if match == nil {
			continue
		}
		var link string
		_ = json.Unmarshal(match[1], &link) // A malformed link stays empty.
		link = cdnURL(link)
		if link != "" && !slices.ContainsFunc(videos, func(other video) bool { return other.URL == link }) {
			videos = append(videos, video{Quality: version.quality, URL: link})
		}
	}
	return videos
}

var previewImage = regexp.MustCompile(`(?i)<meta[^>]+property="og:image"[^>]+content="([^"]+)"`)

func thumbnail(html []byte) string {
	match := previewImage.FindSubmatch(html)
	if match == nil {
		return ""
	}
	return strings.ReplaceAll(string(match[1]), "&amp;", "&")
}
