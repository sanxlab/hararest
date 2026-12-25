package threads

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const link = "https://threads.net/@user/post/123"

// threadster stands in for the site that finds the files. Its pages are a body
// or a status such as "404", which is a redirect if it is a 3xx one.
type threadster struct {
	cookies        []string
	home, download string
	requests       []*http.Request
	form           string
}

func (s *threadster) answer(w http.ResponseWriter, r *http.Request) {
	s.requests = append(s.requests, r)
	page := s.home
	if r.URL.Path == "/download" {
		page = s.download
		form, _ := io.ReadAll(r.Body)
		s.form = string(form)
	}
	for _, cookie := range s.cookies {
		w.Header().Add("Set-Cookie", cookie)
	}
	if status, err := strconv.Atoi(page); err == nil {
		w.Header().Set("Location", "https://evil.example/")
		w.WriteHeader(status)
		return
	}
	_, _ = io.WriteString(w, page)
}

// get asks the endpoint for the files of a post.
func (s *threadster) get(params ...string) (status int, body string) {
	client := fakeweb.Web{"threadster.app": s.answer}.Client()
	server := web.NewServer(web.Group{
		Prefix: "/api/threads",
		Use:    []web.Middleware{web.ValidateQuery, web.PublicURL(client, "threads.net", "threads.com")},
		Routes: New(client).Routes(),
	})
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest("GET", "/api/threads/download?"+netguard.Query(params...), nil))
	return response.Code, response.Body.String()
}

func token(payload string) string {
	return "header." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".sig"
}

func TestDownload(t *testing.T) {
	file := "https://threadster.app/api/download?token=" + token(`{"url":"https://cdn.example.com/video.mp4?a=1&b=2"}`)
	site := &threadster{
		cookies: []string{"session=abc; Path=/", " ; Secure", "lang=en; Secure"},
		home:    "<html></html>",
		download: `<html><body>
			<div class="download__items_tabs__item" data-index="0">Video</div><div class="download__items_tabs__item" data-index="1"> Photo </div>
			<div class="download_item" data-index="0">
				<img src=""/><img src="https://cdn.example.com/thumb.jpg"/>
				<div class="download__item__profile_pic"><span> @threaduser </span><span>other</span><img src="https://cdn.example.com/avatar.jpg"/></div>
				<div class="download__item__caption__text">
					Hello <b>Threads</b> &amp; friends

					second line
				</div>
				<a class="download__item__download_btn" href="` + file + `">Download</a><a class="download__item__download_btn" href="/other">Download</a>
			</div>
			<div class="download_item" data-index="1"><a class="download__item__download_btn" href="/api/photo?id=1">Download</a></div>
			<div class="download_item" data-index="2"><img src="no-link.jpg"/></div>
		</body></html>`,
	}
	status, body := site.get("url", link)
	var scraped struct {
		Data struct {
			At time.Time `json:"scraped_at"`
		}
	}
	if err := json.Unmarshal([]byte(body), &scraped); err != nil || time.Since(scraped.Data.At).Abs() > time.Minute {
		t.Errorf("scraped_at is not the time: %v", err)
	}
	want := `{"status":"success","data":{"source_url":"https://threads.net/@user/post/123","threadster_url":"https://threadster.app/download","scraped_at":"NOW","count":2,"items":[` +
		`{"index":0,"label":"Video","media_type":"video","username":"@threaduser","caption":"Hello Threads & friends\nsecond line","thumbnail_url":"https://cdn.example.com/thumb.jpg",` +
		`"profile_picture_url":"https://cdn.example.com/avatar.jpg","download_url":"` + file + `","original_media_url":"https://cdn.example.com/video.mp4?a=1&b=2"},` +
		`{"index":1,"label":"Photo","media_type":"image","download_url":"https://threadster.app/api/photo?id=1"}]}}`
	if body = regexp.MustCompile(`"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z"`).ReplaceAllString(body, `"NOW"`); status != 200 || body != want {
		t.Errorf("answer = %d %s\nwant %s", status, body, want)
	}

	if len(site.requests) != 2 {
		t.Fatalf("%d requests, want 2", len(site.requests))
	}
	home, form := site.requests[0], site.requests[1]
	if home.Method != "GET" || home.URL.String() != "https://threadster.app/" || home.Header.Get("Cookie")+home.Header.Get("Origin") != "" {
		t.Errorf("first request = %s %s %v", home.Method, home.URL, home.Header)
	}
	if form.Method != "POST" || form.URL.String() != "https://threadster.app/download" || site.form != "url=https%3A%2F%2Fthreads.net%2F%40user%2Fpost%2F123" {
		t.Errorf("second request = %s %s with %s", form.Method, form.URL, site.form)
	}
	for name, value := range map[string]string{"Cookie": "session=abc; lang=en", "Content-Type": "application/x-www-form-urlencoded", "Origin": "https://threadster.app", "Referer": "https://threadster.app/"} {
		if form.Header.Get(name) != value {
			t.Errorf("%s = %q, want %q", name, form.Header.Get(name), value)
		}
	}
	for _, r := range site.requests {
		if !strings.Contains(r.UserAgent(), "Chrome/124.0") || !strings.HasPrefix(r.Header.Get("Accept"), "text/html,") {
			t.Errorf("headers = %v", r.Header)
		}
	}
}

func TestFiles(t *testing.T) {
	const file = `<a class="download__item__download_btn" href="https://threadster.app/file">Download</a>`
	tab := func(index, label string) string {
		return `<div class="download__items_tabs__item" data-index="` + index + `">` + label + `</div>`
	}
	for _, tt := range []struct{ name, page, want string }{
		{"a video", tab("0", "VIDEO 1") + `<div class="download_item" data-index="0">` + file, `{"index":0,"label":"VIDEO 1","media_type":"video","download_url":"https://threadster.app/file"}`},
		{"a gif", tab("3", "A Gif image") + `<div class="download_item" data-index=" 3px">` + file, `{"index":3,"label":"A Gif image","media_type":"gif","download_url":"https://threadster.app/file"}`},
		{"an image", tab("1", "first") + tab("1", "Image\n 2") + tab("1", " ") + `<div class="download_item" data-index="1">` + file, `{"index":1,"label":"Image\n2","media_type":"image","download_url":"https://threadster.app/file"}`},
		{"another file", tab("0", "Audio") + `<div class="download_item" data-index="0">` + file, `{"index":0,"label":"Audio","media_type":"media","download_url":"https://threadster.app/file"}`},
		{"a file without a tab", tab("x", "Video") + `<div class="download_item" data-index="-1">` + file, `{"index":-1,"download_url":"https://threadster.app/file"}`},
		{"a file without a number", tab("x", "Video") + `<div class="download_item" data-index="x">` + file, `{"download_url":"https://threadster.app/file"}`},
		{"the address of a file", `<div class="download_item"><a class="download__item__download_btn" href=" HTTPS://CDN.Example.com:443/a/../b c.mp4?q=é 'x'#top ">`, `{"download_url":"https://cdn.example.com/b%20c.mp4?q=%C3%A9%20%27x%27#top"}`},
	} {
		status, body := (&threadster{home: "<html>", download: tt.page}).get("url", link)
		if _, items, _ := strings.Cut(body, `"count":1,"items":`); status != 200 || items != "["+tt.want+"]}}" {
			t.Errorf("%s gave %d %s\nwant %s", tt.name, status, body, tt.want)
		}
	}
}

func TestOriginalAddress(t *testing.T) {
	encoded := func(payload string) string { return base64.URLEncoding.EncodeToString([]byte(payload)) }
	for token, want := range map[string]string{
		token(`{"url":"https://cdn.example.com/ü?>"}`): "https://cdn.example.com/ü?>",
		"a." + encoded(`{"url":"padded"}`):             "padded",
		"a." + encoded(`{"url":"two parts","exp":1}`):  "two parts",
		token(`{"url":5}`):                             "",
		token(`{"url":""}`):                            "",
		token("null"):                                  "",
		token("text"):                                  "",
		"a.b.c":                                        "",
		"only":                                         "",
		"":                                             "",
	} {
		page := `<div class="download_item"><a class="download__item__download_btn" href="/file?token=` + netguard.EncodeURIComponent(token) + `">Download</a></div>`
		status, body := (&threadster{home: "<html>", download: page}).get("url", link)
		var found struct {
			Data struct {
				Items []struct {
					URL string `json:"original_media_url"`
				}
			}
		}
		if err := json.Unmarshal([]byte(body), &found); err != nil || status != 200 || found.Data.Items[0].URL != want || (want == "") == strings.Contains(body, "original_media_url") {
			t.Errorf("the token %s gave %d %s, want %q", token, status, body, want)
		}
	}
}

func TestFailures(t *testing.T) {
	const none = "No downloadable media found. The post may be private, deleted, unsupported, or Threadster returned: "
	for _, tt := range []struct {
		home, download string
		status         int
		message        string
		requests       int
	}{
		{"302", "", 503, "Failed to open Threadster home page: HTTP 302 Found", 1},
		{"403", "", 503, "Failed to open Threadster home page: HTTP 403 Forbidden", 1},
		{"home", "500", 503, "Failed to scrape Threadster download page: HTTP 500 Internal Server Error", 2},
		{"home", "303", 503, "Failed to scrape Threadster download page: HTTP 303 See Other", 2},
		{"home", "", 404, none + "unknown page", 2},
		{"home", "<title>\n Not found \n\n 404 </title><svg><title>x</title></svg>", 404, none + "Not found\n404", 2},
		{"home", `<div class="download_item"><a class="download__item__download_btn" href="javascript:void(0)"></a></div><div class="download_item"><a class="download__item__download_btn" href=""></a></div>`, 404, none + "unknown page", 2},
		{"home", strings.Repeat("x", 5<<20+1), 500, "Internal Server Error", 2},
	} {
		site := &threadster{home: tt.home, download: tt.download}
		status, body := site.get("url", link)
		var failure struct{ Message string }
		if err := json.Unmarshal([]byte(body), &failure); err != nil || status != tt.status || failure.Message != tt.message || len(site.requests) != tt.requests {
			t.Errorf("%s, %.200s gave %d %s after %d requests, want %d %q after %d", tt.home, tt.download, status, body, len(site.requests), tt.status, tt.message, tt.requests)
		}
	}
}

func TestLinks(t *testing.T) {
	for _, tt := range []struct {
		params []string
		status int
		want   string
	}{
		{nil, 400, "URL is required"},
		{[]string{"url", "https://google.com/test"}, 403, "Domain google.com is not allowed."},
		{[]string{"url", "https://user:pass@threads.com/post/1"}, 400, "URL credentials"},
		{[]string{"url", " HTTPS://WWW.Threads.com:443/a/../@user/post/1?x=ä 'b'#top"}, 200, `"source_url":"https://www.threads.com/@user/post/1?x=%C3%A4%20%27b%27#top"`},
		{[]string{"url", "http://threads.net"}, 200, `"source_url":"http://threads.net/"`},
	} {
		site := &threadster{home: "home", download: `<div class="download_item"><a class="download__item__download_btn" href="/file"></a></div>`}
		status, body := site.get(tt.params...)
		if status != tt.status || !strings.Contains(body, tt.want) || status != 200 && len(site.requests) > 0 {
			t.Errorf("%q gave %d %s after %d requests, want %d %s", tt.params, status, body, len(site.requests), tt.status, tt.want)
		}
	}
}

// The module does not rely on what runs before it.
func TestOwnChecks(t *testing.T) {
	ask := func(client *netguard.Client, link string) error {
		routes := New(client).Routes()
		download := slices.IndexFunc(routes, func(route web.Route) bool { return route.Method == "GET" && route.Path == "/download" })
		if download < 0 {
			t.Fatal("there is no route")
		}
		return routes[download].Handler(httptest.NewRecorder(), httptest.NewRequest("GET", "/download?"+netguard.Query("url", link), nil))
	}
	for _, link := range []string{"https://example.com/@user/post/1", "https://threads.net.example.com/", "ftp://threads.net/", "threads.net", "https://"} {
		if err := ask(fakeweb.Web{}.Client(), link); apperr.Status(err) != 400 || err.Error() != "Missing or invalid Threads URL argument." {
			t.Errorf("%s gave %v", link, err)
		}
	}
	client := netguard.New()
	client.Lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
	}
	if err := ask(client, link); !errors.Is(err, netguard.ErrRestricted) {
		t.Errorf("a private address gave %v", err)
	}
}
