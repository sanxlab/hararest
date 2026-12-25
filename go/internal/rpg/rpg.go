// Package rpg serves the RPG website and passes its API calls to the bot.
package rpg

import (
	"net/http"

	"github.com/sanxlab/hararest/go/internal/clientip"
	"github.com/sanxlab/hararest/go/internal/web"
)

type Options struct {
	Upstream, Secret string
	Assets           string // Directory of the website.
	Clients          clientip.Resolver
}

// Group is everything below /rpg.
func Group(options Options) web.Group {
	return web.Group{Prefix: "/rpg", Use: []web.Middleware{private, gateway(options), website(options.Assets)}}
}

// private keeps the pages and answers of a player out of caches, and other
// sites out of the page.
func private(next web.Handler) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		header := w.Header()
		header.Set("Cache-Control", "no-store")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
			"img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		return next(w, r)
	}
}
