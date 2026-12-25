// Package twitter finds the videos and photos of posts on X.
package twitter

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// Service answers /api/twitter.
type Service struct {
	client *netguard.Client
}

// New returns a service that asks SaveTwitter through client.
func New(client *netguard.Client) *Service { return &Service{client: client} }

// Routes are the endpoints below /api/twitter.
func (s *Service) Routes() []web.Route {
	return []web.Route{{Method: "GET", Path: "/download", Handler: s.download}}
}

// media is what can be downloaded from a post.
type media struct {
	Status    string `json:"status"`
	InputURL  string `json:"input_url"`
	SearchURL string `json:"search_url"`
	Links     []link `json:"media_links"`
}

var (
	errBlocked     = apperr.New(503, "Blocked by Cloudflare challenge while scraping.")
	errUnreachable = apperr.New(502, "Unable to contact the Twitter download provider. Try again later.")

	challenge = regexp.MustCompile(`(?i)just a moment|cf-chl-`)
	// Settings in a script of the landing page.
	searchSetting   = regexp.MustCompile(`k_url_search\s*=\s*['"]([^'"]+)['"]`)
	languageSetting = regexp.MustCompile(`k_lang\s*=\s*['"]([^'"]+)['"]`)
)

func setting(page []byte, name *regexp.Regexp, usual string) string {
	if match := name.FindSubmatch(page); match != nil {
		return string(match[1])
	}
	return usual
}

func (s *Service) download(w http.ResponseWriter, r *http.Request) error {
	address := web.Query(r).Get("url")
	if address == "" {
		return apperr.New(400, "URL is required")
	}
	post, err := netguard.ParseURL(strings.TrimSpace(address))
	if err != nil {
		return err
	}
	found, err := s.lookup(r.Context(), post.String())
	if err != nil {
		return err
	}
	return web.Success(w, r, found)
}

func (s *Service) lookup(ctx context.Context, post string) (*media, error) {
	visit := newVisit(s.client)
	page, err := visit.request(ctx, landing, "")
	if err != nil {
		return nil, err
	}
	if challenge.Match(page) {
		return nil, errBlocked
	}
	endpoint, err := resolve(landing, setting(page, searchSetting, "/api/ajaxSearch"))
	if err != nil {
		return nil, errUnreachable
	}
	if !isProvider(endpoint) {
		return nil, apperr.New(502, "SaveTwitter returned an invalid search endpoint.")
	}
	token := find(string(page), `input[name="cf-turnstile-response"]`).AttrOr("value", "")
	body, err := visit.request(ctx, endpoint, netguard.Query(
		"q", post, "lang", setting(page, languageSetting, "en"), "cftoken", strings.TrimSpace(token),
	))
	if err != nil {
		return nil, err
	}
	links, err := readAnswer(body)
	if err != nil {
		return nil, err
	}
	return &media{Status: "ok", InputURL: post, SearchURL: endpoint.String(), Links: links}, nil
}

func readAnswer(body []byte) ([]link, error) {
	if bytes.Contains(bytes.ToLower(body), []byte("just a moment")) {
		return nil, errBlocked
	}
	var answer struct{ Status, Data, Msg string }
	err := json.Unmarshal(body, &answer)
	// Data and Msg can also be something else than text; they count as missing then.
	if _, mismatch := errors.AsType[*json.UnmarshalTypeError](err); err != nil && !mismatch {
		return nil, apperr.New(500, "SaveTwitter response is not valid JSON.")
	}
	if answer.Status != "ok" {
		return nil, apperr.Newf(500, "Unexpected status: %s", cmp.Or(answer.Status, "unknown"))
	}
	links := readLinks(answer.Data)
	if len(links) == 0 {
		return nil, apperr.New(404, explanation(answer.Data, answer.Msg))
	}
	return links, nil
}
