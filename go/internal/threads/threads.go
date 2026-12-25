// Package threads reads posts from Threads. The site threadster.app finds the
// files for it.
package threads

import (
	"bytes"
	"cmp"
	"context"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

const (
	homePage     = "https://threadster.app/"
	downloadPage = "https://threadster.app/download"
)

var (
	hosts   = []string{"threads.net", "threads.com"}
	headers = map[string]string{
		"User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36",
		"Accept":     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
	}
)

// Service reads posts.
type Service struct{ client *netguard.Client }

// New returns a Service that asks Threadster with client.
func New(client *netguard.Client) *Service { return &Service{client} }

// Routes are the endpoints below /api/threads.
func (s *Service) Routes() []web.Route {
	return []web.Route{{Method: "GET", Path: "/download", Handler: s.download}}
}

type post struct {
	SourceURL     string `json:"source_url"`
	ThreadsterURL string `json:"threadster_url"`
	ScrapedAt     string `json:"scraped_at"`
	Count         int    `json:"count"`
	Items         []item `json:"items"`
}

func (s *Service) download(w http.ResponseWriter, r *http.Request) error {
	link := web.Query(r).Get("url")
	if link == "" {
		return apperr.New(400, "URL is required")
	}
	source := parseURL(link)
	if source == nil || !netguard.AllowedHost(source.Hostname(), hosts) {
		return apperr.New(400, "Missing or invalid Threads URL argument.")
	}
	page, err := s.find(r.Context(), source.String())
	if err != nil {
		return err
	}
	items := readItems(page)
	if len(items) == 0 {
		title := cleanText(page.Find("title").First().Text())
		return apperr.New(404, "No downloadable media found. The post may be private, deleted, unsupported, or Threadster returned: "+cmp.Or(title, "unknown page"))
	}
	return web.Success(w, r, post{source.String(), downloadPage, web.ISOTime(time.Now()), len(items), items})
}

// find asks Threadster for the page with the files of a post. Like a browser it
// opens the home page first and returns its cookies with the form.
func (s *Service) find(ctx context.Context, source string) (*goquery.Document, error) {
	home, err := s.open(ctx, netguard.Request{URL: homePage, Header: headers}, "Failed to open Threadster home page")
	if err != nil {
		return nil, err
	}
	form := maps.Clone(headers)
	form["Origin"] = "https://threadster.app"
	form["Referer"] = homePage
	if cookies := readCookies(home.Header); cookies != "" {
		form["Cookie"] = cookies
	}
	answer, err := s.open(ctx, netguard.Request{Method: "POST", URL: downloadPage, Header: form, Body: []byte(netguard.Query("url", source))}, "Failed to scrape Threadster download page")
	if err != nil {
		return nil, err
	}
	return goquery.NewDocumentFromReader(bytes.NewReader(answer.Body))
}

func (s *Service) open(ctx context.Context, request netguard.Request, failure string) (*netguard.Response, error) {
	request.Timeout = 45 * time.Second
	answer, err := s.client.Do(ctx, request)
	if status := netguard.StatusOf(err); status != 0 {
		return nil, apperr.Newf(502, "%s: HTTP %d %s", failure, status, http.StatusText(status))
	}
	return answer, err
}

// readCookies is what a browser would send back after an answer with header.
func readCookies(header http.Header) string {
	var cookies []string
	for _, line := range header.Values("Set-Cookie") {
		cookie, _, _ := strings.Cut(line, ";")
		if cookie = strings.TrimSpace(cookie); cookie != "" {
			cookies = append(cookies, cookie)
		}
	}
	return strings.Join(cookies, "; ")
}

// parseURL reads a web address, or gives nil if raw is none.
func parseURL(raw string) *url.URL {
	address, err := netguard.ParseURL(raw)
	if err != nil || address.Scheme != "http" && address.Scheme != "https" {
		return nil
	}
	return address
}
