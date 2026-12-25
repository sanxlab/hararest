// Package pixiv searches and reads Pixiv artworks.
package pixiv

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// Service reads Pixiv through the web API of its own site.
type Service struct{ client *netguard.Client }

// New makes a service that reaches Pixiv through client.
func New(client *netguard.Client) *Service { return &Service{client} }

// Routes lists the endpoints of this package.
func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Method: "GET", Path: "/", Handler: s.artwork},
		{Method: "GET", Path: "/search", Handler: s.search},
		{Method: "GET", Path: "/user", Handler: s.user},
	}
}

func (s *Service) artwork(w http.ResponseWriter, r *http.Request) error {
	params := web.Query(r)
	reference := cmp.Or(params.Get("id"), params.Get("url"))
	if reference == "" {
		return apperr.New(400, "Pixiv ID or URL (id / url) is required")
	}
	id := artworkID(reference)
	if id == "" {
		return apperr.New(400, "Invalid Pixiv ID or artwork URL")
	}
	found, err := s.findArtwork(r.Context(), id)
	if err != nil {
		return err
	}
	return success(w, r, found)
}

func (s *Service) search(w http.ResponseWriter, r *http.Request) error {
	params := web.Query(r)
	query := params.Get("q")
	if query == "" {
		return apperr.New(400, "Search query (q) is required")
	}
	mode := cmp.Or(mode(params), "all")
	if isTrue(params.Get("nsfw")) {
		mode = "r18"
	}
	found, err := s.findWorks(r.Context(), query, mode)
	if err != nil {
		return err
	}
	return success(w, r, struct {
		Results []match `json:"results"`
	}{found})
}

func (s *Service) user(w http.ResponseWriter, r *http.Request) error {
	params := web.Query(r)
	reference := cmp.Or(params.Get("id"), params.Get("url"), params.Get("userId"), params.Get("user"))
	if reference == "" {
		return apperr.New(400, "Pixiv user ID or URL (id / url) is required")
	}
	id := userID(reference)
	if id == "" {
		return apperr.New(400, "Invalid Pixiv user ID or profile URL")
	}
	nsfw := isTrue(params.Get("nsfw"))
	found, err := s.findUser(r.Context(), id, filter{
		onlyNSFW: nsfw || mode(params) == "r18",
		onlySafe: (params.Has("nsfw") && !nsfw) || mode(params) == "safe",
	})
	if err != nil {
		return err
	}
	return success(w, r, found)
}

// success answers in the form that clients of these endpoints have always got.
func success(w http.ResponseWriter, r *http.Request, data any) error {
	return web.JSON(w, r, http.StatusOK, struct {
		Success bool `json:"success"`
		Data    any  `json:"data"`
	}{true, data})
}

func isTrue(value string) bool { return value == "true" || value == "1" }

// mode is the requested mode, or "" when there is none that Pixiv knows.
func mode(params web.Params) string {
	if mode := params.Get("mode"); slices.Contains([]string{"r18", "safe", "all"}, mode) {
		return mode
	}
	return ""
}

var (
	idFormat    = regexp.MustCompile(`^[1-9]\d*$`)
	artworkPath = regexp.MustCompile(`^/(?:[a-z]{2}/)?artworks/([1-9]\d*)/?$`)
	userPath    = regexp.MustCompile(`^/(?:[a-z]{2}/)?users/([1-9]\d*)/?$`)
)

// artworkID reads the id of an artwork from the id itself or the address of
// its page. It is empty when there is none.
func artworkID(reference string) string {
	reference = strings.TrimSpace(reference)
	if idFormat.MatchString(reference) {
		return reference
	}
	return pageID(reference, artworkPath, "illust_id", "/member_illust.php")
}

func userID(reference string) string {
	reference = strings.TrimSpace(reference)
	if idFormat.MatchString(reference) {
		return reference
	}
	if !strings.HasPrefix(reference, "http://") && !strings.HasPrefix(reference, "https://") {
		reference = "https://" + reference
	}
	return pageID(reference, userPath, "id", "/member.php", "/member_illust.php")
}

// pageID finds an id in the address of a page on Pixiv: in its path, or, for
// one of the older pages, in a parameter.
func pageID(raw string, path *regexp.Regexp, parameter string, older ...string) string {
	address, err := netguard.ParseURL(raw)
	if err != nil || !onPixiv(address) {
		return ""
	}
	if match := path.FindStringSubmatch(address.EscapedPath()); match != nil {
		return match[1]
	}
	if id := address.Query().Get(parameter); slices.Contains(older, address.EscapedPath()) && idFormat.MatchString(id) {
		return id
	}
	return ""
}

func onPixiv(address *url.URL) bool {
	port, isWeb := map[string]string{"https": "443", "http": "80"}[address.Scheme]
	password, _ := address.User.Password()
	return isWeb && address.User.Username() == "" && password == "" && (address.Port() == "" || address.Port() == port) &&
		netguard.AllowedHost(address.Hostname(), []string{"pixiv.net"})
}

var headers = map[string]string{
	"User-Agent":      "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36",
	"Accept-Language": "en-US,en;q=0.9",
	"Referer":         "https://www.pixiv.net/",
}

// answer is what every endpoint of the web API sends.
type answer struct {
	Error bool
	Body  json.RawMessage
}

// ask requests a path of the web API. An answer that is not JSON has no body.
func (s *Service) ask(ctx context.Context, path string) (answer, error) {
	var found answer
	response, err := s.client.Do(ctx, netguard.Request{URL: "https://www.pixiv.net/ajax/" + path, Header: headers})
	if err == nil {
		_ = response.JSON(&found)
	}
	return found, err
}

// hasBody reports whether the body is an object or a list.
func (a answer) hasBody() bool { return len(a.Body) > 0 && (a.Body[0] == '{' || a.Body[0] == '[') }

// read fills target with what the body has. Fields that are missing or have
// another type stay empty, because Pixiv sends [] for an object without
// fields and null for what it hides.
func (a answer) read(target any) { _ = json.Unmarshal(a.Body, target) }
