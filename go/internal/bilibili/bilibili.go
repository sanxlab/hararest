// Package bilibili reads videos and posts from Bilibili.
package bilibili

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

var (
	sites      = []string{"bilibili.com", "www.bilibili.com", "m.bilibili.com"}
	shortHosts = []string{"b23.tv", "bili2233.cn"}
	// Where a short link may lead, subdomains included.
	redirectHosts = []string{"bilibili.com", "b23.tv", "bili2233.cn"}

	opusPath  = regexp.MustCompile(`^/opus/([1-9]\d{0,24})/?$`)
	videoPath = regexp.MustCompile(`^/video/(BV[0-9A-Za-z]{10}|av[1-9]\d*)/?$`)

	errAddress = apperr.New(400, "Use a bilibili.com/video/BV..., /video/av..., or /opus/... URL.")
	errLogin   = apperr.New(502, "Bilibili requires a valid BILIBILI_SESSDATA login cookie.")
)

// headers are what Bilibili's servers expect. Clients get them too, because
// they need them to download the files.
var headers = map[string]string{
	"Referer":    "https://www.bilibili.com/",
	"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
}

// qualities are the names of Bilibili's quality numbers.
var qualities = []struct {
	name   string
	number json.Number
}{{"360p", "16"}, {"480p", "32"}, {"720p", "64"}, {"720p60", "74"}, {"1080p", "80"}, {"1080p60", "116"}, {"4k", "120"}}

// Service reads videos and posts.
type Service struct {
	client *netguard.Client
	// The headers above plus the login cookie, for api.bilibili.com only.
	apiHeaders map[string]string
}

// New takes the value of a SESSDATA login cookie. Without one, Bilibili only
// shows what everybody may see. A configured helper asks Bilibili for us.
func New(client *netguard.Client, helper *homehelper.Helper, session string) *Service {
	apiHeaders := maps.Clone(headers)
	if session != "" {
		apiHeaders["Cookie"] = "SESSDATA=" + encodeSession(session)
	}
	if helper.Configured() {
		client = home{helper: helper}.through(client)
	}
	return &Service{client, apiHeaders}
}

// encodeSession escapes a cookie value. One copied from a browser may already
// contain escapes such as %2C, which must not become %252C.
func encodeSession(session string) string {
	if plain, err := url.PathUnescape(session); err == nil && utf8.ValidString(plain) {
		session = plain
	}
	return netguard.EncodeURIComponent(session)
}

// Routes are the endpoints below /api/bilibili.
func (s *Service) Routes() []web.Route {
	return []web.Route{{Method: "GET", Path: "/", Handler: s.download}, {Method: "GET", Path: "/download", Handler: s.download}}
}

func (s *Service) download(w http.ResponseWriter, r *http.Request) error {
	data, err := s.read(r.Context(), web.Query(r))
	if err != nil {
		return err
	}
	return web.Success(w, r, data)
}

// read finds out what a link leads to and reads that.
func (s *Service) read(ctx context.Context, params web.Params) (any, error) {
	if !params.Has("url") {
		return nil, apperr.New(400, "URL is required.")
	}
	quality, err := qualityNumber(cmp.Or(strings.ToLower(params.Get("quality")), "1080p"))
	if err != nil {
		return nil, err
	}
	address, err := s.resolve(ctx, params.Get("url"))
	if err != nil {
		return nil, err
	}
	if match := opusPath.FindStringSubmatch(address.EscapedPath()); match != nil {
		if params.Has("page") {
			return nil, apperr.New(400, "The page parameter is only supported for videos.")
		}
		return s.opus(ctx, match[1])
	}
	match := videoPath.FindStringSubmatch(address.EscapedPath())
	if match == nil {
		return nil, errAddress
	}
	page, err := pageNumber(params, address)
	if err != nil {
		return nil, err
	}
	return s.video(ctx, match[1], page, quality)
}

func qualityNumber(name string) (json.Number, error) {
	var names []string
	for _, quality := range qualities {
		if quality.name == name {
			return quality.number, nil
		}
		names = append(names, quality.name)
	}
	return "", apperr.Newf(400, "Invalid quality. Choose %s.", strings.Join(names, ", "))
}

// resolve checks where an address leads, and follows it when it is a short
// link. Bilibili's page behind that stays closed, because only its address
// matters.
func (s *Service) resolve(ctx context.Context, raw string) (*url.URL, error) {
	address, err := parseURL(raw)
	if err != nil {
		return nil, err
	}
	if slices.Contains(sites, address.Host) {
		return address, nil
	}
	if !slices.Contains(shortHosts, address.Host) {
		return nil, apperr.New(400, "Unsupported Bilibili domain.")
	}
	page, err := s.client.Follow(ctx, netguard.Request{URL: address.String(), Header: headers}, redirectHosts, readable)
	if _, public := errors.AsType[*apperr.Error](err); public {
		return nil, err
	} else if err != nil {
		return nil, apperr.New(502, "Unable to resolve Bilibili short link.")
	}
	if address, err = parseURL(page.URL.String()); err != nil || !slices.Contains(sites, address.Host) {
		return nil, errAddress
	}
	return address, nil
}

// readable reports whether address names a video or a post.
func readable(address *url.URL) bool {
	path := address.EscapedPath()
	return slices.Contains(sites, address.Host) && (opusPath.MatchString(path) || videoPath.MatchString(path))
}

// pageNumber is the part of a video to read: the page parameter, or p in the
// link.
func pageNumber(params web.Params, address *url.URL) (int, error) {
	var linked web.Params
	for _, param := range web.Query(&http.Request{URL: address}) {
		if param.Name == "p" {
			param.Name = "page"
			linked = append(linked, param)
		}
	}
	if len(linked) > 1 {
		return 0, apperr.New(400, "Bilibili URL must contain only one p parameter.")
	}
	if !params.Has("page") {
		params = linked
	}
	return params.Integer("page", 1, 10000)
}

// parseURL reads an address. One without a protocol uses HTTPS.
func parseURL(raw string) (*url.URL, error) {
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	return netguard.ParseURL(raw)
}
