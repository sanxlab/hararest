package nsfw

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/sanxlab/hararest/go/internal/config"
	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

var account = config.Rule34{URL: "https://api.rule34.xxx", UserID: "12345", Key: "secret-rule34-key"}

func newSite(service *Service) http.Handler {
	return web.NewServer(web.Group{Prefix: "/api/nsfw", Use: []web.Middleware{web.ValidateQuery}, Routes: service.Routes()})
}

func get(site http.Handler, target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	site.ServeHTTP(recorder, httptest.NewRequest("GET", "/api/nsfw"+target, nil))
	return recorder
}

// everywhere gives all providers the same handler.
func everywhere(handler http.HandlerFunc) fakeweb.Web {
	internet := fakeweb.Web{}
	for _, host := range []string{"api.rule34.xxx", "danbooru.donmai.us", "api.waifu.im", "nhentai.net", "purrbot.site"} {
		internet[host] = handler
	}
	return internet
}

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestRequests(t *testing.T) {
	const rule34 = "https://api.rule34.xxx/index.php?page=dapi&s=post&q=index&json=1&limit="
	const credentials = "&user_id=12345&api_key=secret-rule34-key"
	for target, want := range map[string]string{
		"/rule34?tags=sample_tag":                     rule34 + "10&tags=sample_tag" + credentials,
		"/rule34?tags=sample_tag+other&limit=5&pid=2": rule34 + "5&tags=sample_tag+other&pid=2" + credentials,
		"/rule34?tags=+sample%26_tag*~+&limit=1000":   rule34 + "1000&tags=sample%26_tag*%7E" + credentials,
		"/rule34?tags=sample_tag&pid=0":               rule34 + "10&tags=sample_tag&pid=0" + credentials,
		"/rule34?tags=sample_tag&pid=01000":           rule34 + "10&tags=sample_tag&pid=1000" + credentials,
		"/danbooru?tags=sample+tag&limit=5":           "https://danbooru.donmai.us/posts.json?limit=5&tags=sample%20tag+rating:explicit",
		"/danbooru?tags=sample_tag&limit=200":         "https://danbooru.donmai.us/posts.json?limit=200&tags=sample_tag+rating:explicit",
		"/danbooru?tags=a%26limit%3D9":                "https://danbooru.donmai.us/posts.json?limit=10&tags=a%26limit%3D9+rating:explicit",
		"/waifu?tag=sample":                           "https://api.waifu.im/images?IncludedTags=sample&IsNsfw=true",
		"/waifu?tag=sample&nsfw=true":                 "https://api.waifu.im/images?IncludedTags=sample&IsNsfw=true",
		"/waifu?tag=sample&nsfw=false":                "https://api.waifu.im/images?IncludedTags=sample&IsNsfw=false",
		"/nhentai/gallery/123":                        "https://nhentai.net/api/v2/galleries/123",
		"/nhentai/search?query=sample+title":          "https://nhentai.net/api/v2/search?query=sample%20title",
		"/purrbot/Sample_Tag-2":                       "https://purrbot.site/api/img/nsfw/Sample_Tag-2/gif",
	} {
		var asked string
		var headers http.Header
		site := newSite(New(everywhere(func(w http.ResponseWriter, r *http.Request) {
			asked, headers = r.URL.String(), r.Header
			_, _ = io.WriteString(w, ` [{"id": 90071992547409931, "b": "<é>", "a": null}] `)
		}).Client(), account))
		response := get(site, target)
		if want := `{"status":"success","data":[{"id":90071992547409931,"b":"<é>","a":null}]}`; response.Code != 200 || response.Body.String() != want {
			t.Errorf("%s gave %d %s, want %s", target, response.Code, response.Body, want)
		}
		if asked != want {
			t.Errorf("%s asked\n%s, want\n%s", target, asked, want)
		}
		if headers.Get("Accept") != "application/json" || !strings.HasPrefix(headers.Get("User-Agent"), "Mozilla/5.0 (Windows NT 10.0; Win64; x64)") {
			t.Errorf("%s sent %v", target, headers)
		}
	}
}

func TestInvalidRequests(t *testing.T) {
	const pid, limit = `Parameter \"pid\" must be an integer between 0 and 1000.`, `Parameter \"limit\" must be an integer between 1 and `
	site := newSite(New(fakeweb.Web{}.Client(), account))
	for target, want := range map[string]string{
		"/rule34":                         `Query parameter \"tags\" is required.`,
		"/rule34?tags=+":                  `Parameter \"tags\" must be a non-empty string.`,
		"/rule34?tags=a&limit=0":          limit + "1000.",
		"/rule34?tags=a&limit=NaN":        limit + "1000.",
		"/rule34?tags=a&limit=1001":       limit + "1000.",
		"/rule34?tags=a&limit=0&pid=-1":   limit + "1000.",
		"/rule34?tags=a&pid=-1":           pid,
		"/rule34?tags=a&pid=abc":          pid,
		"/rule34?tags=a&pid=1.5":          pid,
		"/rule34?tags=a&pid=%2B5":         pid,
		"/rule34?tags=a&pid=1001":         pid,
		"/danbooru":                       `Query parameter \"tags\" is required.`,
		"/danbooru?tags=a&limit=0":        limit + "200.",
		"/danbooru?tags=a&limit=NaN":      limit + "200.",
		"/danbooru?tags=a&limit=201":      limit + "200.",
		"/waifu":                          `Query parameter \"tag\" is required.`,
		"/waifu?tag=a&nsfw=maybe":         `Parameter \"nsfw\" must be true or false.`,
		"/waifu?tag=a&nsfw=TRUE":          `Parameter \"nsfw\" must be true or false.`,
		"/nhentai/gallery/abc123":         `Path parameter \"id\" is required.`,
		"/nhentai/gallery/0":              `Path parameter \"id\" is required.`,
		"/nhentai/gallery/12%2F3":         `Path parameter \"id\" is required.`,
		"/nhentai/search":                 `Query parameter \"query\" is required.`,
		"/nhentai/search?query=a&query=b": `Parameter \"query\" must be a non-empty string.`,
		"/nhentai/pdf/abc":                `Path parameter \"id\" harus berupa angka positif.`,
		"/nhentai/pdf/0123":               `Path parameter \"id\" harus berupa angka positif.`,
		"/purrbot/bad%2Fcategory":         `Path parameter \"category\" is required.`,
		"/purrbot/1sample":                `Path parameter \"category\" is required.`,
	} {
		response := get(site, target)
		if want := `{"status":"fail","message":"` + want + `"}`; response.Code != 400 || response.Body.String() != want {
			t.Errorf("%s gave %d %s, want %s", target, response.Code, response.Body, want)
		}
	}
}

func TestFailures(t *testing.T) {
	const refused, invalid, failed = "%s menolak akses atau mengembalikan halaman verifikasi.",
		"%s mengembalikan respons JSON tidak valid atau halaman verifikasi.", "Gagal mengambil data dari %s."
	routes := map[string]string{
		"/rule34?tags=a": "Rule34", "/danbooru?tags=a": "Danbooru", "/waifu?tag=a": "WaifuIm", "/nhentai/gallery/1": "NHentai Gallery",
		"/nhentai/search?query=a": "NHentai Search", "/purrbot/a": "PurrBot",
	}
	for name, test := range map[string]struct {
		handler http.HandlerFunc
		want    string
	}{
		"403":               {answer(403, "private-token"), "%s menolak akses atau sedang tidak tersedia (HTTP 403)."},
		"503":               {answer(503, "private-token"), "%s menolak akses atau sedang tidak tersedia (HTTP 503)."},
		"404":               {answer(404, `{"error":"private-token"}`), failed},
		"429":               {answer(429, ""), failed},
		"500":               {answer(500, "<html>"), failed},
		"redirect":          {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "https://purrbot.site/", 302) }, failed},
		"too large":         {answer(200, `"`+strings.Repeat("x", 5<<20)+`"`), failed},
		"HTML":              {answer(200, "<html>blocked</html>"), refused},
		"doctype":           {answer(200, "<!DOCTYPE html><title>Verification</title>"), refused},
		"challenge":         {answer(200, "Just a moment"), refused},
		"no key":            {answer(200, "Missing authentication. Go to the site for more information"), refused},
		"Cloudflare":        {answer(200, "cloudflare"), refused},
		"JavaScript":        {answer(200, "Enable JavaScript"), refused},
		"refused in quotes": {answer(200, `"Missing authentication"`), refused},
		"old API":           {answer(200, "Use new API"), "%s API telah usang atau berubah."},
		"broken JSON":       {answer(200, `{broken-json`), invalid},
		"text":              {answer(200, `sample`), invalid},
	} {
		for target, source := range routes {
			requests := 0
			site := newSite(New(everywhere(func(w http.ResponseWriter, r *http.Request) { requests++; test.handler(w, r) }).Client(), account))
			response := get(site, target)
			if want := `{"status":"error","message":"` + strings.ReplaceAll(test.want, "%s", source) + `"}`; response.Code != 503 || response.Body.String() != want || requests != 1 {
				t.Errorf("%s: %s gave %d %s after %d requests, want %s", name, target, response.Code, response.Body, requests, want)
			}
		}
	}
	// A host that does not answer. The reason may hold the address with the key.
	for target, source := range routes {
		response := get(newSite(New(fakeweb.Web{}.Client(), account)), target)
		if want := `{"status":"error","message":"` + strings.ReplaceAll(failed, "%s", source) + `"}`; response.Code != 503 || response.Body.String() != want {
			t.Errorf("no answer: %s gave %d %s, want %s", target, response.Code, response.Body, want)
		}
	}
}

func TestOddAnswers(t *testing.T) {
	const empty, object = `{"status":"success","data":[]}`, `{"status":"error","message":"Rule34 mengembalikan respons yang tidak sesuai."}`
	for _, test := range [][3]string{
		{"/rule34?tags=a", " \n", empty},
		{"/rule34?tags=a", "[]", empty},
		{"/rule34?tags=a", `{"success":"false","message":"sample"}`, object},
		{"/rule34?tags=a", `null`, object},
		{"/rule34?tags=a", `"sample"`, object},
		{"/danbooru?tags=a", "[]", empty},
		{"/danbooru?tags=a", " ", `{"status":"error","message":"Danbooru mengembalikan respons JSON tidak valid atau halaman verifikasi."}`},
		{"/waifu?tag=a", `{"source":"Cloudflare","results":[]}`, `{"status":"success","data":{"source":"Cloudflare","results":[]}}`},
		{"/waifu?tag=a", `null`, `{"status":"success","data":null}`},
		{"/waifu?tag=a", `"sample"`, `{"status":"success","data":"sample"}`},
	} {
		if response := get(newSite(New(everywhere(answer(200, test[1])).Client(), account)), test[0]); response.Body.String() != test[2] {
			t.Errorf("%s with %q gave %d %s, want %s", test[0], test[1], response.Code, response.Body, test[2])
		}
	}
}

func TestRule34Settings(t *testing.T) {
	for base, want := range map[string]string{
		"":                                 "https://api.rule34.xxx/index.php?",
		"https://api.rule34.xxx/":          "https://api.rule34.xxx/index.php?",
		"https://api.rule34.xxx/index.php": "https://api.rule34.xxx/index.php?",
		"https://api.rule34.xxx/mirror//":  "https://api.rule34.xxx/mirror/index.php?",
		"http://api.rule34.xxx/mirror/index.php/": "http://api.rule34.xxx/mirror/index.php?",
	} {
		var asked string
		site := newSite(New(everywhere(func(w http.ResponseWriter, r *http.Request) {
			asked = r.URL.String()
			_, _ = io.WriteString(w, "[]")
		}).Client(), config.Rule34{URL: base, UserID: "12345", Key: "secret-rule34-key"}))
		if response := get(site, "/rule34?tags=a"); response.Code != 200 || !strings.HasPrefix(asked, want) {
			t.Errorf("%q asked %s: %d %s", base, asked, response.Code, response.Body)
		}
	}

	at := func(url string) config.Rule34 { return config.Rule34{URL: url, UserID: "12345", Key: "secret"} }
	for _, settings := range []config.Rule34{
		{}, {UserID: "12345"}, {Key: "secret"}, at("not-a-url"), at("https://"), at("ftp://api.rule34.xxx"), at("https://user:pass@api.rule34.xxx"),
		at("https://user@api.rule34.xxx"), at("https://api.rule34.xxx/?key=value"), at("https://api.rule34.xxx/#fragment"),
	} {
		site := newSite(New(fakeweb.Web{}.Client(), settings))
		if response := get(site, "/rule34?tags=a"); response.Code != 500 || response.Body.String() != `{"status":"error","message":"Internal Server Error"}` {
			t.Errorf("%+v gave %d %s", settings, response.Code, response.Body)
		}
		// The request is checked first.
		if response := get(site, "/rule34?tags=a&pid=1001"); response.Code != 400 {
			t.Errorf("%+v gave %d %s", settings, response.Code, response.Body)
		}
	}
}
