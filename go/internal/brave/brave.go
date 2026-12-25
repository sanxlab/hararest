// Package brave searches the web with Brave.
package brave

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

const (
	timeout  = 15 * time.Second
	maxBytes = 5 << 20
)

var (
	errUnreachable = apperr.New(502, "Unable to reach Brave Search API.")
	errInvalid     = apperr.New(502, "Brave Search API returned invalid JSON data.")
)

// Service answers searches with the Brave Search API.
type Service struct {
	client *netguard.Client
	key    string
}

// New makes a service that pays for its searches with key. Without a key every
// search fails.
func New(client *netguard.Client, key string) *Service { return &Service{client, key} }

// Routes lists the endpoints of this package.
func (s *Service) Routes() []web.Route {
	return []web.Route{{Method: "GET", Path: "/search", Handler: s.search}}
}

func (s *Service) search(w http.ResponseWriter, r *http.Request) error {
	params := web.Query(r)
	query := params.Get("q")
	if query == "" {
		return apperr.New(400, `Query parameter "q" is required.`)
	}
	count, err := params.Integer("num", 5, 20)
	if err != nil {
		return err
	}
	if s.key == "" {
		return apperr.New(500, "BRAVE_SEARCH_API_KEY is not configured.")
	}
	started := time.Now()
	body, err := s.ask(r.Context(), query, count)
	if err != nil {
		return err
	}
	results, err := parse(body, count)
	if err != nil {
		return err
	}
	return web.Success(w, r, struct {
		Results      []result `json:"results"`
		TotalResults string   `json:"totalResults"` // Brave does not estimate how many there are.
		SearchTime   float64  `json:"searchTime"`   // Seconds.
	}{results, strconv.Itoa(len(results)), math.Round(time.Since(started).Seconds()*100) / 100})
}

func (s *Service) ask(ctx context.Context, query string, count int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	response, err := s.client.Open(ctx, netguard.Request{
		URL: "https://api.search.brave.com/res/v1/web/search?" + netguard.Query("q", query, "count", strconv.Itoa(count)),
		Header: map[string]string{
			"Accept": "application/json", "Accept-Language": "*", "User-Agent": "node", "X-Subscription-Token": s.key,
		},
	})
	if err != nil {
		// Without the address: it holds what the user searched for.
		slog.Error("Brave Search API request failed", "error", errors.Unwrap(err))
		return nil, errUnreachable
	}
	defer response.Body.Close()
	switch status := response.StatusCode; {
	case slices.Contains([]int{301, 302, 303, 307, 308}, status): // The key stays with Brave.
		slog.Error("Brave Search API request failed", "error", "unexpected redirect", "status", status)
		return nil, errUnreachable
	case status == http.StatusTooManyRequests:
		return nil, apperr.Newf(503, "Brave Search API error: %d", status)
	case status < 200 || status > 299:
		return nil, apperr.Newf(502, "Brave Search API error: %d", status)
	}
	body, err := netguard.ReadLimited(response, maxBytes)
	if errors.Is(err, netguard.ErrTooLarge) {
		return nil, apperr.New(502, "Upstream response exceeds the size limit.")
	} else if err != nil {
		return nil, errInvalid
	}
	return body, nil
}

type result struct {
	Title     string `json:"title"`
	Link      string `json:"link"`
	Snippet   any    `json:"snippet"`
	Thumbnail *any   `json:"thumbnail,omitempty"`
}

// parse returns the first count web results.
func parse(body []byte, count int) ([]result, error) {
	var page any
	err := json.Unmarshal(body, &page)
	list, sent := object(object(page)["web"])["results"]
	entries, isList := list.([]any)
	if err != nil || page == nil || (sent && !isList) {
		return nil, errInvalid
	}
	results := []result{}
	for _, entry := range entries {
		fields := object(entry)
		title, named := fields["title"].(string)
		link, linked := fields["url"].(string)
		if !named || !linked {
			continue
		}
		found := result{Title: title, Link: link, Snippet: ""}
		if description := fields["description"]; description != nil {
			found.Snippet = description
		}
		if source, sent := object(fields["thumbnail"])["src"]; sent {
			found.Thumbnail = &source
		}
		if results = append(results, found); len(results) == count {
			break
		}
	}
	return results, nil
}

// object returns the fields of a JSON object. Any other value has none, so
// something unexpected in one place does not cost the client the rest.
func object(value any) map[string]any {
	fields, _ := value.(map[string]any)
	return fields
}
