// Package xiaohongshu reads posts from Xiaohongshu.
package xiaohongshu

import (
	"context"
	"net/http"
	"regexp"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

var (
	hosts    = []string{"xiaohongshu.com", "xhslink.com"}
	postPath = regexp.MustCompile(`(?i)/(?:explore|discovery/item)/([\da-f]+)`)

	// headers ask for the page that phones get.
	headers = map[string]string{
		"User-Agent": "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Mobile Safari/537.36",
		"Accept":     "text/html,application/xhtml+xml",
	}
)

// Service reads posts.
type Service struct{ client *netguard.Client }

// New returns a Service that fetches pages with client.
func New(client *netguard.Client) *Service { return &Service{client} }

// Routes are the endpoints below /api/xiaohongshu.
func (s *Service) Routes() []web.Route {
	return []web.Route{{Method: "GET", Path: "/", Handler: s.download}}
}

func (s *Service) download(w http.ResponseWriter, r *http.Request) error {
	link := web.Query(r).Get("url")
	if link == "" {
		return apperr.New(400, "URL is required")
	}
	result, err := s.read(r.Context(), link)
	if err != nil {
		return err
	}
	return web.Success(w, r, result)
}

func (s *Service) read(ctx context.Context, link string) (*post, error) {
	address, err := netguard.ParseURL(link)
	if err != nil {
		return nil, err
	}
	page, err := s.client.Page(ctx, netguard.Request{URL: link, Header: headers}, hosts)
	if err != nil {
		return nil, err
	}
	state, err := readState(page.Body)
	if err != nil {
		return nil, err
	}
	var id string
	if match := postPath.FindStringSubmatch(address.EscapedPath()); match != nil {
		id = match[1]
	}
	return readPost(state, id)
}
