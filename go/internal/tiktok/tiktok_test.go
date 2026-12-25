package tiktok

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// server mounts the routes like the app does.
func server(internet fakeweb.Web, ytdlp string, processes *limiter.Limiter) http.Handler {
	client := internet.Client()
	return web.NewServer(web.Group{
		Prefix: "/api/tiktok",
		Use:    []web.Middleware{web.ValidateQuery, web.PublicURL(client, "tiktok.com")},
		Routes: New(client, ytdlp, processes).Routes(),
	})
}

func get(t *testing.T, handler http.Handler, target string) (status int, body string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), "GET", "/api/tiktok"+target, nil))
	return recorder.Code, recorder.Body.String()
}

// tikwm answers every request to TikWM the same way and notes what was asked.
type tikwm struct {
	status int
	header map[string]string
	body   string
	asked  []string
}

func (p *tikwm) get(t *testing.T, target string) (status int, body string) {
	t.Helper()
	internet := fakeweb.Web{"www.tikwm.com": func(w http.ResponseWriter, r *http.Request) {
		form, _ := io.ReadAll(r.Body)
		p.asked = append(p.asked, fmt.Sprintf("%s %s %s %s", r.Method, r.URL, r.Header.Get("Content-Type"), form))
		for name, value := range p.header {
			w.Header().Set(name, value)
		}
		w.WriteHeader(p.status)
		_, _ = io.WriteString(w, p.body)
	}}
	return get(t, server(internet, "/does/not/exist", limiter.New(1, 0, time.Second)), target)
}

const form = "application/x-www-form-urlencoded"

func TestDownload(t *testing.T) {
	const nobody = `"musicInfo":{"id":"","name":"","cover":"","author":"","duration":0}`
	const noAuthor = `"author":{"id":"","username":"","nickname":"","avatar":""}`
	for name, tt := range map[string]struct{ data, want string }{
		"video": {
			`{"id":"720938293","region":"US","title":"A \ud83d\ude3a & <b>","cover":"https:\/\/cdn.example\/c.jpg","duration":60,"size":1024,
			  "play":"https:\/\/cdn.example\/v.mp4","wmplay":"https:\/\/cdn.example\/mark.mp4","music":"https:\/\/cdn.example\/m.mp3",
			  "music_info":{"id":"m1","title":"Song","cover":"c.jpg","author":"Singer","duration":10,"play":"x"},
			  "play_count":100,"digg_count":7,"comment_count":10,"share_count":5,"download_count":1,"create_time":1678787878,
			  "author":{"id":"a1","unique_id":"user","nickname":"Nick","avatar":"a.jpg"}}`,
			`{"id":"720938293","region":"US","title":"A 😺 & <b>","cover":"https://cdn.example/c.jpg","duration":60,"size":1024,` +
				`"video":"https://cdn.example/v.mp4","images":null,"music":"https://cdn.example/m.mp3",` +
				`"musicInfo":{"id":"m1","name":"Song","cover":"c.jpg","author":"Singer","duration":10},` +
				`"played":100,"comments":10,"share":5,"download":1,"uploaded":1678787878,` +
				`"author":{"id":"a1","username":"user","nickname":"Nick","avatar":"a.jpg"}}`,
		},
		"album": {
			`{"id":"1","play":"https://cdn.example/song.mp3","images":["https://cdn.example/1.jpg","https://cdn.example/2.jpg"]}`,
			`{"id":"1","video":null,"images":["https://cdn.example/1.jpg","https://cdn.example/2.jpg"],` + nobody + `,` + noAuthor + `}`,
		},
		"video with an empty album": {
			`{"id":"123","images":[],"play":"video.mp4"}`,
			`{"id":"123","video":"video.mp4","images":null,` + nobody + `,` + noAuthor + `}`,
		},
		"values keep their type, and only what is missing is left out": {
			`{"id":0,"video_id":12345678901234567890,"region":null,"title":false,"duration":"60","size":1.5,"play":null,"images":null,
			  "music_info":{"id":null,"title":5},"author":{"id":7}}`,
			`{"id":12345678901234567890,"region":null,"title":false,"duration":"60","size":1.5,"video":null,"images":null,` +
				`"musicInfo":{"id":"","name":5,"cover":"","author":"","duration":0},"author":{"id":7,"username":"","nickname":"","avatar":""}}`,
		},
		// PHP writes an empty object as [].
		"no details at all": {`{"id":"","video_id":"","music_info":[],"author":"x"}`, `{"id":"","images":null,` + nobody + `,` + noAuthor + `}`},
	} {
		t.Run(name, func(t *testing.T) {
			provider := tikwm{status: 200, body: `{"code":0,"msg":"success","data":` + tt.data + `}`}
			status, body := provider.get(t, "/download?url=https://tiktok.com/video/123?a=b%26c")
			if want := `{"status":"success","data":` + tt.want + `}`; status != 200 || body != want {
				t.Errorf("got %d %s\nwant    %s", status, body, want)
			}
			if want := []string{"POST https://www.tikwm.com/api/ " + form + " url=https%3A%2F%2Ftiktok.com%2Fvideo%2F123%3Fa%3Db%26c"}; !slices.Equal(provider.asked, want) {
				t.Errorf("asked %q, want %q", provider.asked, want)
			}
		})
	}
}

func TestTrending(t *testing.T) {
	for query, region := range map[string]string{"": "US", "?region=id": "ID", "?region=JP": "JP"} {
		provider := tikwm{status: 200, body: `{"code":0,"data":[{"video_id":"v1","title":"Trending","music_info":{},"author":{}},{"id":"v2"}]}`}
		status, body := provider.get(t, "/trending"+query)
		if status != 200 || !strings.Contains(body, `"data":[{"id":"v1","title":"Trending",`) || !strings.Contains(body, `{"id":"v2",`) {
			t.Errorf("%q gave %d %s", query, status, body)
		}
		if want := []string{"POST https://www.tikwm.com/api/feed/list " + form + " region=" + region}; !slices.Equal(provider.asked, want) {
			t.Errorf("%q asked %q, want %q", query, provider.asked, want)
		}
	}
	empty := tikwm{status: 200, body: `{"code":0,"data":[]}`}
	if status, body := empty.get(t, "/trending"); status != 200 || body != `{"status":"success","data":[]}` {
		t.Errorf("an empty feed gave %d %s", status, body)
	}
}

func TestSearch(t *testing.T) {
	provider := tikwm{status: 200, body: `{"code":0,"data":{"videos":[],"cursor":15,"hasMore":true}}`}
	for _, tt := range []struct{ query, form string }{
		{"/search?query=kucing+lucu", "keywords=kucing%20lucu&count=15"},
		{"/search?query=a%26b&cursor=1%26count%3D999", "keywords=a%26b&count=15&cursor=1%26count%3D999"},
	} {
		provider.asked = nil
		status, body := provider.get(t, tt.query)
		if want := `{"status":"success","data":{"lists":[],"nextId":15,"next":true}}`; status != 200 || body != want {
			t.Errorf("%s gave %d %s, want %s", tt.query, status, body, want)
		}
		if want := []string{"POST https://www.tikwm.com/api/feed/search " + form + " " + tt.form}; !slices.Equal(provider.asked, want) {
			t.Errorf("%s asked %q, want %q", tt.query, provider.asked, want)
		}
	}
	provider.body = `{"code":0,"data":{"videos":[{"id":"1"}]}}`
	if status, body := provider.get(t, "/search?query=x"); status != 200 || !strings.HasPrefix(body, `{"status":"success","data":{"lists":[{"id":"1",`) || !strings.HasSuffix(body, `]}}`) {
		t.Errorf("a last page gave %d %s; the client must not see values that TikWM left out", status, body)
	}
}

func TestProviderFailures(t *testing.T) {
	routes := map[string]string{"download": "/download?url=https://tiktok.com/video/1", "trending": "/trending", "search": "/search?query=x"}
	for operation, target := range routes {
		for _, tt := range []struct {
			status         int
			body, addition string
		}{
			{403, "blocked", " (HTTP 403)"},
			{302, "", " (HTTP 302)"},
			{500, `{"code":0,"data":[]}`, " (HTTP 500)"},
			{200, `{"code":-1,"msg":"Authorization=private-token"}`, ""},
			{200, `{"code":"0","data":[]}`, ""},
			{200, `{"data":[]}`, ""},
			{200, `{"code":0,"data":null}`, ""},
			{200, `{"code":0}`, ""},
			{200, `null`, ""},
			{200, `<html>`, ""},
			{200, `{"code":0,"data":[]`, ""},
			{200, `{"code":0,"data":[]} trailing`, ""},
		} {
			provider := tikwm{status: tt.status, body: tt.body, header: map[string]string{"Location": "https://www.tikwm.com/other"}}
			status, body := provider.get(t, target)
			if want := `{"status":"error","message":"TikTok ` + operation + ` request failed` + tt.addition + `."}`; status != 503 || body != want {
				t.Errorf("%s with %d %s gave %d %s, want %s", operation, tt.status, tt.body, status, body, want)
			}
			if len(provider.asked) != 1 {
				t.Errorf("%s with %d asked %q, want one request", operation, tt.status, provider.asked)
			}
		}
	}
	for _, tt := range []struct{ target, data string }{
		{routes["trending"], `{}`}, {routes["trending"], `[null]`},
		{routes["search"], `[]`}, {routes["search"], `{"videos":{}}`}, {routes["search"], `{"videos":[null]}`},
	} {
		provider := tikwm{status: 200, body: `{"code":0,"data":` + tt.data + `}`}
		if status, body := provider.get(t, tt.target); status != 503 {
			t.Errorf("%s with %s gave %d %s, want a failure", tt.target, tt.data, status, body)
		}
	}
}

func TestSearchBehindABrowserChallenge(t *testing.T) {
	provider := tikwm{status: 403, header: map[string]string{"Cf-Mitigated": "challenge"}}
	status, body := provider.get(t, "/search?query=kucing")
	if want := `{"status":"error","message":"Pencarian TikTok sedang tidak tersedia karena penyedia datanya menolak akses otomatis."}`; status != 503 || body != want {
		t.Errorf("got %d %s, want %s", status, body, want)
	}
	if _, body := provider.get(t, "/trending"); !strings.Contains(body, "TikTok trending request failed (HTTP 403).") {
		t.Errorf("trending gave %s", body)
	}
}

func TestInvalidParameters(t *testing.T) {
	for target, message := range map[string]string{
		"/download":                "URL is required",
		"/trending?region=USA":     "Region must be a two-letter country code.",
		"/trending?region=1D":      "Region must be a two-letter country code.",
		"/search":                  "Query is required",
		"/search?query=%20":        `Parameter \"query\" must be a non-empty string.`,
		"/user":                    "Username is required",
		"/user?username=a&cursor=": `Parameter \"cursor\" must be a non-empty string.`,
	} {
		provider := tikwm{status: 200}
		status, body := provider.get(t, target)
		if want := `{"status":"fail","message":"` + message + `"}`; status != 400 || body != want || provider.asked != nil {
			t.Errorf("%s gave %d %s after %q, want %s", target, status, body, provider.asked, want)
		}
	}
}
