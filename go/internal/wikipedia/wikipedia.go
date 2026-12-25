// Package wikipedia searches and reads Wikipedia.
package wikipedia

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// Service reads the Wikipedia of any language.
type Service struct{ client *netguard.Client }

// New makes a service that reaches Wikipedia through client.
func New(client *netguard.Client) *Service { return &Service{client} }

// Routes lists the endpoints of this package.
func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Method: "GET", Path: "/scrape", Handler: s.scrape},
		{Method: "GET", Path: "/search", Handler: s.search},
	}
}

func (s *Service) scrape(w http.ResponseWriter, r *http.Request) error {
	params := web.Query(r)
	if !params.Has("url") {
		return apperr.New(400, `Query parameter "url" is required.`)
	}
	source, err := articleURL(new(url.URL), params.Get("url"))
	if err != nil {
		return err
	}
	response, err := s.fetch(r.Context(), source.String(), "text/html")
	if netguard.StatusOf(err) == http.StatusNotFound {
		return errNotFound
	} else if err != nil {
		return public(err, "Failed to fetch Wikipedia article.")
	}
	found, err := parse(response.Body, source)
	if err != nil {
		return public(err, "Failed to fetch Wikipedia article.")
	}
	return web.Success(w, r, found)
}

var languageFormat = regexp.MustCompile(`^[a-z][a-z0-9-]{0,19}$`)

type match struct {
	PageID  int64  `json:"page_id"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

func (s *Service) search(w http.ResponseWriter, r *http.Request) error {
	params := web.Query(r)
	if !params.Has("q") {
		return apperr.New(400, `Query parameter "q" is required.`)
	}
	limit, err := params.Integer("limit", 5, 10)
	if err != nil {
		return err
	}
	query := strings.TrimFunc(params.Get("q"), blank)
	if length := web.Length(query); length == 0 || length > 300 {
		return apperr.New(400, "Search query must contain 1–300 characters.")
	}
	language := cmp.Or(params.Get("lang"), "id")
	if !languageFormat.MatchString(language) {
		return apperr.New(400, "Invalid Wikipedia language.")
	}
	matches, err := s.find(r.Context(), "https://"+language+".wikipedia.org", query, limit)
	if err != nil {
		return public(err, "Failed to search Wikipedia.")
	}
	return web.Success(w, r, struct {
		Query    string  `json:"query"`
		Language string  `json:"language"`
		Count    int     `json:"count"`
		Results  []match `json:"results"`
	}{query, language, len(matches), matches})
}

func (s *Service) find(ctx context.Context, site, query string, limit int) ([]match, error) {
	response, err := s.fetch(ctx, site+"/w/api.php?"+netguard.Query(
		"action", "query", "list", "search", "srsearch", query, "srnamespace", "0", "srlimit", strconv.Itoa(limit),
		"format", "json", "formatversion", "2", "srprop", "snippet",
	), "application/json")
	if err != nil {
		return nil, err
	}
	var answer struct {
		Query struct {
			Search []struct {
				PageID  int64
				Title   string
				Snippet *string
			}
		}
	}
	invalid := apperr.New(502, "Invalid Wikipedia search response.")
	if response.JSON(&answer) != nil || answer.Query.Search == nil {
		return nil, invalid
	}
	matches := []match{}
	for _, page := range answer.Query.Search {
		if page.PageID <= 0 || page.Title == "" || page.Snippet == nil {
			return nil, invalid
		}
		snippet, err := goquery.NewDocumentFromReader(strings.NewReader(*page.Snippet))
		if err != nil {
			return nil, err
		}
		address := site + "/wiki/" + netguard.EncodeURIComponent(strings.ReplaceAll(page.Title, " ", "_"))
		matches = append(matches, match{page.PageID, page.Title, address, clean(snippet.Text())})
	}
	return matches[:min(limit, len(matches))], nil
}

func (s *Service) fetch(ctx context.Context, address, accept string) (*netguard.Response, error) {
	return s.client.Page(ctx, netguard.Request{
		URL:    address,
		Header: map[string]string{"Accept": accept, "User-Agent": "Hararest/1.0 (Wikipedia article scraper)"},
	}, []string{"wikipedia.org"})
}

// public keeps an error that is meant for the client and hides any other
// behind message.
func public(err error, message string) error {
	if _, own := errors.AsType[*apperr.Error](err); own {
		return err
	}
	return apperr.New(502, message)
}
