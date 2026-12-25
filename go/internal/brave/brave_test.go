package brave

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// search sends one request to a server whose provider answers with api.
func search(key, query string, api http.HandlerFunc) *httptest.ResponseRecorder {
	service := New(fakeweb.Web{"api.search.brave.com": api}.Client(), key)
	server := web.NewServer(web.Group{Prefix: "/api/brave", Use: []web.Middleware{web.ValidateQuery}, Routes: service.Routes()})
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, httptest.NewRequest("GET", "/api/brave/search"+query, nil))
	return recorder
}

func says(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestRefusesBadRequestsBeforeAskingTheProvider(t *testing.T) {
	const badNumber = `{"status":"fail","message":"Parameter \"num\" must be an integer between 1 and 20."}`
	for name, tt := range map[string]struct {
		key, query string
		status     int
		body       string
	}{
		"no query":       {"key", "", 400, `{"status":"fail","message":"Query parameter \"q\" is required."}`},
		"blank query":    {"key", "?q=%20", 400, `{"status":"fail","message":"Parameter \"q\" must be a non-empty string."}`},
		"too many":       {"key", "?q=test&num=21", 400, badNumber},
		"none":           {"key", "?q=test&num=0", 400, badNumber},
		"not a number":   {"key", "?q=test&num=2cats", 400, badNumber},
		"no key, bad":    {"", "?q=test&num=21", 400, badNumber},
		"no key":         {"", "?q=test", 500, `{"status":"error","message":"Internal Server Error"}`},
		"unknown method": {"key", "/more?q=test", 404, `{"status":"fail","message":"Can't find /api/brave/search/more?q=test on this server!"}`},
	} {
		t.Run(name, func(t *testing.T) {
			response := search(tt.key, tt.query, func(http.ResponseWriter, *http.Request) { t.Error("the provider was asked") })
			if response.Code != tt.status || response.Body.String() != tt.body {
				t.Errorf("got %d %s, want %d %s", response.Code, response.Body, tt.status, tt.body)
			}
		})
	}
}

func TestAsksTheProvider(t *testing.T) {
	for query, want := range map[string]string{
		"?q=kucing+%26+anjing*~&num=3": "q=kucing+%26+anjing*%7E&count=3",
		"?q=test":                      "q=test&count=5",
	} {
		response := search("test-key", query, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/res/v1/web/search" || r.URL.RawQuery != want {
				t.Errorf("request = %s %s, want the query %s", r.Method, r.URL, want)
			}
			for name, want := range map[string]string{
				"X-Subscription-Token": "test-key", "Accept": "application/json", "Accept-Language": "*", "User-Agent": "node",
			} {
				if got := r.Header.Get(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			_, _ = io.WriteString(w, `{}`)
		})
		if response.Code != 200 {
			t.Errorf("%s gave %d %s", query, response.Code, response.Body)
		}
	}
}

var elapsed = regexp.MustCompile(`"searchTime":0(\.\d\d?)?}`)

func TestResults(t *testing.T) {
	for name, tt := range map[string]struct{ provider, want string }{
		"maps what the provider found": {
			`{"web":{"results":[{"title":"A <b> & c","url":"https:\/\/example.com","description":"Text","thumbnail":{"src":"https://imgs.example/1.jpg","original":"x"}}]}}`,
			`{"results":[{"title":"A <b> & c","link":"https://example.com","snippet":"Text","thumbnail":"https://imgs.example/1.jpg"}],"totalResults":"1",`,
		},
		"skips entries without a title or address": {
			`{"web":{"results":[null,"text",7,{"title":"Missing URL"},{"url":"https://example.com"},{"title":1,"url":"https://example.com"},{"title":"","url":""}]}}`,
			`{"results":[{"title":"","link":"","snippet":""}],"totalResults":"1",`,
		},
		"keeps at most the requested number": {
			`{"web":{"results":[null,{"title":"1","url":"a"},{"title":"2","url":"b"},{"title":"3","url":"c"}]}}`,
			`{"results":[{"title":"1","link":"a","snippet":""},{"title":"2","link":"b","snippet":""}],"totalResults":"2",`,
		},
		"passes on unexpected values": {
			`{"web":{"results":[{"title":"1","url":"a","description":null,"thumbnail":"b"},{"title":"2","url":"b","description":7,"thumbnail":{"src":null}}]}}`,
			`{"results":[{"title":"1","link":"a","snippet":""},{"title":"2","link":"b","snippet":7,"thumbnail":null}],"totalResults":"2",`,
		},
		"no web results":  {`{"query":{}}`, `{"results":[],"totalResults":"0",`},
		"null web":        {`{"web":null}`, `{"results":[],"totalResults":"0",`},
		"unexpected web":  {`{"web":"text"}`, `{"results":[],"totalResults":"0",`},
		"not even object": {`[]`, `{"results":[],"totalResults":"0",`},
	} {
		t.Run(name, func(t *testing.T) {
			response := search("key", "?q=test&num=2", says(200, tt.provider))
			body := response.Body.String()
			if response.Code != 200 || !strings.HasPrefix(body, `{"status":"success","data":`+tt.want) || !elapsed.MatchString(body) {
				t.Errorf("got %d %s, want %s", response.Code, body, tt.want)
			}
		})
	}
}

func TestProviderFailures(t *testing.T) {
	const unreachable, invalid = "Unable to reach Brave Search API.", "Brave Search API returned invalid JSON data."
	for name, tt := range map[string]struct {
		api     http.HandlerFunc
		message string
	}{
		"unauthorized":        {says(401, "error"), "Brave Search API error: 401"},
		"forbidden":           {says(403, "error"), "Brave Search API error: 403"},
		"busy":                {says(429, "error"), "Brave Search API error: 429"},
		"broken":              {says(500, strings.Repeat("x", 6<<20)), "Brave Search API error: 500"},
		"not modified":        {says(304, ""), "Brave Search API error: 304"},
		"HTML":                {says(200, "<html>error</html>"), invalid},
		"empty":               {says(200, ""), invalid},
		"null":                {says(200, "null"), invalid},
		"null results":        {says(200, `{"web":{"results":null}}`), invalid},
		"results of a sort":   {says(200, `{"web":{"results":{"0":{}}}}`), invalid},
		"more than 5 MB":      {says(200, strings.Repeat(" ", 5<<20)+"{}"), "Upstream response exceeds the size limit."},
		"redirect":            {says(302, ""), unreachable},
		"redirect elsewhere":  {http.RedirectHandler("https://example.com/", 308).ServeHTTP, unreachable},
		"claims more than 5M": {func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Content-Length", "6000000") }, "Upstream response exceeds the size limit."},
	} {
		t.Run(name, func(t *testing.T) {
			response := search("key", "?q=test", tt.api)
			if want := `{"status":"error","message":"` + tt.message + `"}`; response.Code != 503 || response.Body.String() != want {
				t.Errorf("got %d %.200s, want 503 %s", response.Code, response.Body, want)
			}
		})
	}
	t.Run("no connection", func(t *testing.T) {
		service := New(fakeweb.Web{}.Client(), "key")
		recorder := httptest.NewRecorder()
		web.NewServer(web.Group{Routes: service.Routes()}).ServeHTTP(recorder, httptest.NewRequest("GET", "/search?q=test", nil))
		if want := `{"status":"error","message":"` + unreachable + `"}`; recorder.Code != 503 || recorder.Body.String() != want {
			t.Errorf("got %d %s, want 503 %s", recorder.Code, recorder.Body, want)
		}
	})
}
