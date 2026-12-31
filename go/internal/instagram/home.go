package instagram

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// homeTimeout covers the helper's own limits (1 s queue + 14 s yt-dlp).
const homeTimeout = 16 * time.Second

var (
	// errNoAnswer means that home could not tell what is in the post.
	errNoAnswer = errors.New("no answer from the home helper")

	// yt-dlp's wording for a post that a visitor does not get to see. Only home is
	// believed, because Instagram may refuse other addresses altogether.
	hidden = regexp.MustCompile(`(?i)empty media response|restricted video|only available for registered users`)
)

// askHome looks a post up through the home helper, because Instagram refuses
// Heroku. No account is involved there either.
func (s *Service) askHome(ctx context.Context, page string) (*post, error) {
	if !s.helper.Configured() {
		return nil, errNoAnswer
	}
	question, _ := web.Encode(struct { // A string always encodes.
		URL string `json:"url"`
	}{page})
	response, err := s.helper.Do(ctx, homehelper.Request{
		Method: http.MethodPost, Path: "/instagram", Body: question, Header: map[string]string{"Content-Type": "application/json"},
		Timeout: homeTimeout, MaxBytes: 2 << 20,
	})
	var reply struct {
		Entries       []entry
		Error, Detail string
	}
	if err == nil {
		err = decode(response.Body, &reply)
	}
	switch {
	case err != nil:
		slog.Warn("Instagram home lookup failed", "error", "request_failed") // The error itself names the home server.
		return nil, errNoAnswer
	case response.Status == http.StatusOK:
		return gather(reply.Entries, onInstagram)
	case reply.Error == "not_a_post":
		return nil, errNotPost
	case hidden.MatchString(reply.Detail) || restricted.MatchString(reply.Detail):
		return nil, errUnavailable
	}
	slog.Warn("Instagram home lookup failed", "status", response.Status, "error", reply.Error, "detail", reply.Detail)
	return nil, errNoAnswer
}

// onInstagram refuses links to anything but Instagram's own media servers:
// whoever asked opens them.
func onInstagram(link string) error {
	address, err := netguard.ParseURL(link)
	if err != nil || address.Scheme != "https" || !netguard.AllowedHost(address.Hostname(), []string{"cdninstagram.com", "fbcdn.net"}) {
		return errFailed
	}
	return nil
}
