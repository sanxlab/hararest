// Package nsfw passes searches on to sites with content for adults and makes
// PDFs of their books.
package nsfw

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/config"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

const userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

// Service serves the endpoints below /api/nsfw.
type Service struct {
	client *netguard.Client
	rule34 config.Rule34

	building sync.Mutex // One PDF at a time.
	maxPDF   int64
}

// New makes the service. rule34 names the account that Rule34 asks for.
func New(client *netguard.Client, rule34 config.Rule34) *Service {
	return &Service{client: client, rule34: rule34, maxPDF: maxPDFBytes}
}

var (
	galleryID    = regexp.MustCompile(`^[1-9][0-9]*$`)
	categoryName = regexp.MustCompile(`(?i)^[a-z][a-z0-9_-]*$`)
)

// Routes are the endpoints below /api/nsfw.
func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Method: "GET", Path: "/rule34", Handler: s.getRule34},
		{Method: "GET", Path: "/danbooru", Handler: s.getDanbooru},
		{Method: "GET", Path: "/waifu", Handler: s.getWaifu},
		{Method: "GET", Path: "/nhentai/gallery/{id}", Handler: s.getGallery},
		{Method: "GET", Path: "/nhentai/search", Handler: s.searchGalleries},
		{Method: "GET", Path: "/nhentai/pdf/{id}", Handler: s.getPDF},
		{Method: "GET", Path: "/purrbot/{category}", Handler: s.getPurrbot},
	}
}

func (s *Service) getRule34(w http.ResponseWriter, r *http.Request) error {
	params := web.Query(r)
	tags := strings.TrimSpace(params.Get("tags"))
	if tags == "" {
		return required("tags")
	}
	limit, err := params.Integer("limit", 10, 1000)
	if err != nil {
		return err
	}
	query := []string{"page", "dapi", "s", "post", "q", "index", "json", "1", "limit", strconv.Itoa(limit), "tags", tags}
	if params.Has("pid") {
		index, err := strconv.ParseUint(params.Get("pid"), 10, 53)
		if err != nil || index > 1000 {
			return apperr.New(400, `Parameter "pid" must be an integer between 0 and 1000.`)
		}
		query = append(query, "pid", strconv.FormatUint(index, 10))
	}
	address, err := s.rule34Address()
	if err != nil {
		return err
	}
	address.RawQuery = netguard.Query(append(query, "user_id", s.rule34.UserID, "api_key", s.rule34.Key)...)
	posts, err := s.fetch(r.Context(), "Rule34", address.String(), "[]") // Nothing found is an empty answer.
	if err != nil {
		return err
	}
	if posts[0] != '[' {
		return apperr.New(502, "Rule34 mengembalikan respons yang tidak sesuai.")
	}
	return web.Success(w, r, posts)
}

func (s *Service) rule34Address() (*url.URL, error) {
	if s.rule34.UserID == "" || s.rule34.Key == "" {
		return nil, apperr.New(500, "RULE34_USER_ID and RULE34_API_KEY are not configured.")
	}
	address, err := netguard.ParseURL(cmp.Or(s.rule34.URL, "https://api.rule34.xxx"))
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Host == "" ||
		address.User != nil || address.RawQuery != "" || address.Fragment != "" {
		return nil, apperr.New(500, "RULE34_API_URL is invalid.")
	}
	address.Path = strings.TrimSuffix(strings.TrimRight(address.Path, "/"), "/index.php") + "/index.php"
	return address, nil
}

func (s *Service) getDanbooru(w http.ResponseWriter, r *http.Request) error {
	params := web.Query(r)
	tags := params.Get("tags")
	if tags == "" {
		return required("tags")
	}
	limit, err := params.Integer("limit", 10, 200)
	if err != nil {
		return err
	}
	return s.pass(w, r, "Danbooru", fmt.Sprintf("https://danbooru.donmai.us/posts.json?limit=%d&tags=%s+rating:explicit", limit, netguard.EncodeURIComponent(tags)))
}

func (s *Service) getWaifu(w http.ResponseWriter, r *http.Request) error {
	params := web.Query(r)
	tag, explicit := params.Get("tag"), "true"
	if tag == "" {
		return required("tag")
	}
	if params.Has("nsfw") {
		explicit = params.Get("nsfw")
	}
	if explicit != "true" && explicit != "false" {
		return apperr.New(400, `Parameter "nsfw" must be true or false.`)
	}
	return s.pass(w, r, "WaifuIm", "https://api.waifu.im/images?IncludedTags="+netguard.EncodeURIComponent(tag)+"&IsNsfw="+explicit)
}

func (s *Service) getGallery(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !galleryID.MatchString(id) {
		return apperr.New(400, `Path parameter "id" is required.`)
	}
	return s.pass(w, r, "NHentai Gallery", "https://nhentai.net/api/v2/galleries/"+id)
}

func (s *Service) searchGalleries(w http.ResponseWriter, r *http.Request) error {
	query := web.Query(r).Get("query")
	if query == "" {
		return required("query")
	}
	return s.pass(w, r, "NHentai Search", "https://nhentai.net/api/v2/search?query="+netguard.EncodeURIComponent(query))
}

func (s *Service) getPurrbot(w http.ResponseWriter, r *http.Request) error {
	category := r.PathValue("category")
	if !categoryName.MatchString(category) {
		return apperr.New(400, `Path parameter "category" is required.`)
	}
	return s.pass(w, r, "PurrBot", "https://purrbot.site/api/img/nsfw/"+category+"/gif")
}

func required(name string) error {
	return apperr.Newf(400, "Query parameter %q is required.", name)
}

// pass answers with what a provider says.
func (s *Service) pass(w http.ResponseWriter, r *http.Request, source, address string) error {
	data, err := s.fetch(r.Context(), source, address, "")
	if err != nil {
		return err
	}
	return web.Success(w, r, data)
}

// A provider that turns us away often says so with status 200.
var refusal = regexp.MustCompile(`(?i)<html|<!doctype|Just a moment|Missing authentication|Cloudflare|Enable JavaScript`)

// fetch returns the JSON of a provider as it is. empty is what an answer
// without a body means.
func (s *Service) fetch(ctx context.Context, source, address, empty string) (json.RawMessage, error) {
	response, err := s.client.Do(ctx, netguard.Request{URL: address, Header: map[string]string{
		"User-Agent": userAgent, "Accept": "application/json",
	}})
	if status := netguard.StatusOf(err); status == 403 || status == 503 {
		return nil, apperr.Newf(502, "%s menolak akses atau sedang tidak tersedia (HTTP %d).", source, status)
	}
	if err != nil {
		slog.Error(source + " request failed") // The error itself may hold the API key.
		return nil, apperr.Newf(502, "Gagal mengambil data dari %s.", source)
	}
	body := bytes.TrimSpace(response.Body)
	if len(body) == 0 {
		body = []byte(empty)
	}
	valid, text := json.Valid(body), string(body)
	if valid && json.Unmarshal(body, &text) != nil {
		return body, nil // Something else than a text.
	}
	switch {
	case refusal.MatchString(text):
		return nil, apperr.Newf(502, "%s menolak akses atau mengembalikan halaman verifikasi.", source)
	case strings.Contains(text, "Use new API"):
		return nil, apperr.Newf(502, "%s API telah usang atau berubah.", source)
	case !valid:
		return nil, apperr.Newf(502, "%s mengembalikan respons JSON tidak valid atau halaman verifikasi.", source)
	}
	return body, nil
}
