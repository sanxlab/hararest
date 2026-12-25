package web

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/clientip"
)

var securityHeaders = http.Header{
	"Content-Security-Policy": {"default-src 'self';base-uri 'self';font-src 'self' https: data:;form-action 'self';" +
		"frame-ancestors 'self';img-src 'self' data:;object-src 'none';script-src 'self';script-src-attr 'none';" +
		"style-src 'self' https: 'unsafe-inline';upgrade-insecure-requests"},
	"Cross-Origin-Opener-Policy":        {"same-origin"},
	"Cross-Origin-Resource-Policy":      {"same-origin"},
	"Origin-Agent-Cluster":              {"?1"},
	"Referrer-Policy":                   {"no-referrer"},
	"Strict-Transport-Security":         {"max-age=31536000; includeSubDomains"},
	"X-Content-Type-Options":            {"nosniff"},
	"X-Dns-Prefetch-Control":            {"off"},
	"X-Download-Options":                {"noopen"},
	"X-Frame-Options":                   {"SAMEORIGIN"},
	"X-Permitted-Cross-Domain-Policies": {"none"},
	"X-Xss-Protection":                  {"0"},
}

// SecurityHeaders sets the headers Helmet sets by default. There are no CORS
// headers: the bot calls from a server and every page is same-origin.
func SecurityHeaders(next Handler) Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		maps.Copy(w.Header(), securityHeaders)
		return next(w, r)
	}
}

// oneOf compares in constant time, and matches nothing without secrets.
func oneOf(secrets []string) func(provided string) bool {
	expected := make([][32]byte, len(secrets))
	for i, secret := range secrets {
		expected[i] = sha256.Sum256([]byte(secret))
	}
	return func(provided string) bool {
		candidate, found := sha256.Sum256([]byte(provided)), 0
		for _, secret := range expected {
			found |= subtle.ConstantTimeCompare(candidate[:], secret[:])
		}
		return found == 1
	}
}

// APIKey requires one of keys in X-API-Key; more than one allows rotation.
// Without keys the check is off.
func APIKey(keys []string) Middleware {
	matches := oneOf(keys)
	return func(next Handler) Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if len(keys) > 0 && !matches(r.Header.Get("X-API-Key")) {
				return apperr.New(401, "API key tidak valid atau tidak ada.")
			}
			return next(w, r)
		}
	}
}

// OriginCheck decides whether a request came through our Cloudflare zone.
//
// Any Cloudflare customer can point a zone or Worker at this server, so an
// edge address alone does not prove the zone is ours; the secret that our
// Transform Rule adds does. Without secrets only the address is checked.
type OriginCheck struct {
	Enabled bool
	Secrets []string
	Clients clientip.Resolver
}

func (c OriginCheck) Allows(r *http.Request) bool {
	if !c.Enabled {
		return true
	}
	if !clientip.IsCloudflare(c.Clients.Peer(r)) {
		return false
	}
	if len(c.Secrets) == 0 || oneOf(c.Secrets)(r.Header.Get("X-Origin-Secret")) {
		return true
	}
	// Every request landing here means the Transform Rule is missing or stale.
	slog.Warn("Cloudflare request without a valid origin secret")
	return false
}

// CloudflareOnly turns away requests that skip our Cloudflare zone. /health
// stays open, so an uptime probe never breaks; it shows nothing but liveness.
func CloudflareOnly(check OriginCheck) Middleware {
	return func(next Handler) Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if r.URL.Path != "/health" && !check.Allows(r) {
				return apperr.New(403, "Gunakan domain publik; origin tidak menerima akses langsung.")
			}
			return next(w, r)
		}
	}
}

// RateLimit allows each client Max requests per Window.
type RateLimit struct {
	Max     int
	Window  time.Duration
	Message string
	Clients clientip.Resolver
	// Combined sends one RateLimit header instead of three.
	Combined bool

	now func() time.Time
}

type usage struct {
	count int
	reset time.Time
}

func (l RateLimit) Middleware() Middleware {
	now := l.now
	if now == nil {
		now = time.Now
	}
	var lock sync.Mutex
	clients := map[string]*usage{}
	nextSweep := now().Add(l.Window)
	policy := fmt.Sprintf("%d;w=%d", l.Max, int(l.Window.Seconds()))

	count := func(key string) (used int, wait time.Duration) {
		lock.Lock()
		defer lock.Unlock()
		current := now()
		if !current.Before(nextSweep) {
			maps.DeleteFunc(clients, func(_ string, old *usage) bool { return !current.Before(old.reset) })
			nextSweep = current.Add(l.Window)
		}
		client := clients[key]
		if client == nil || !current.Before(client.reset) {
			client = &usage{reset: current.Add(l.Window)}
			clients[key] = client
		}
		client.count++
		return client.count, client.reset.Sub(current)
	}

	return func(next Handler) Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			used, wait := count(l.Clients.RateKey(r))
			seconds := strconv.Itoa(int((wait + time.Second - 1) / time.Second))
			remaining := strconv.Itoa(max(l.Max-used, 0))
			header := w.Header()
			header.Set("RateLimit-Policy", policy)
			if l.Combined {
				header.Set("RateLimit", fmt.Sprintf("limit=%d, remaining=%s, reset=%s", l.Max, remaining, seconds))
			} else {
				header.Set("RateLimit-Limit", strconv.Itoa(l.Max))
				header.Set("RateLimit-Remaining", remaining)
				header.Set("RateLimit-Reset", seconds)
			}
			if used > l.Max {
				header.Set("Retry-After", seconds)
				return JSON(w, r, http.StatusTooManyRequests, Failure{"fail", l.Message})
			}
			return next(w, r)
		}
	}
}
