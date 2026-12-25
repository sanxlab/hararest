// Package pinterest searches and downloads Pinterest pins.
package pinterest

import (
	"context"
	"net/http"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

const userAgent = "Mozilla/5.0"

var hosts = []string{"pinterest.com", "pin.it"}

// Service reads pins and users.
type Service struct{ client *netguard.Client }

// New returns a Service that asks Pinterest with client.
func New(client *netguard.Client) *Service { return &Service{client} }

// Routes are the endpoints below /api/pinterest.
func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Method: "GET", Path: "/", Handler: endpoint(s.download, "URL is required", "url")},
		{Method: "GET", Path: "/search", Handler: endpoint(s.search, "Search query (q) is required", "q")},
		{Method: "GET", Path: "/user", Handler: endpoint(s.user, "Pinterest username or profile URL (username / url) is required", "username", "url", "user", "q")},
	}
}

// endpoint answers with what read finds for the first parameter that is set.
func endpoint[T any](read func(context.Context, string) (T, error), missing string, parameters ...string) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		query := web.Query(r)
		for _, name := range parameters {
			value := query.Get(name)
			if value == "" {
				continue
			}
			data, err := read(r.Context(), value)
			if err != nil {
				return err
			}
			// Clients of this module know success, not status.
			return web.JSON(w, r, http.StatusOK, struct {
				Success bool `json:"success"`
				Data    T    `json:"data"`
			}{true, data})
		}
		return apperr.New(400, missing)
	}
}
