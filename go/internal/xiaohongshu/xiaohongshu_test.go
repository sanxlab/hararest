package xiaohongshu

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// get asks the endpoint for a post whose page is answer: a body, a status such
// as "404", or the address of a redirect. The short link /short leads to it.
func get(answer string, params ...string) (status int, body string, requests []*http.Request) {
	provider := func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r)
		target := answer
		if r.URL.Path == "/short" {
			target = "https://www.xiaohongshu.com/discovery/item/abc"
		}
		if status, err := strconv.Atoi(target); err == nil {
			w.WriteHeader(status)
		} else if strings.HasPrefix(target, "https:") {
			w.Header().Set("Location", target)
			w.WriteHeader(http.StatusFound)
		} else {
			_, _ = io.WriteString(w, target)
		}
	}
	client := fakeweb.Web{"www.xiaohongshu.com": provider, "xhslink.com": provider}.Client()
	server := web.NewServer(web.Group{
		Prefix: "/api/xiaohongshu",
		Use:    []web.Middleware{web.ValidateQuery, web.PublicURL(client, "xiaohongshu.com", "xhslink.com")},
		Routes: New(client).Routes(),
	})
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest("GET", "/api/xiaohongshu?"+netguard.Query(params...), nil))
	return response.Code, response.Body.String(), requests
}

const link = "https://www.xiaohongshu.com/explore/def?xsec_token=fixture"

// page assigns a state the way the site does, with other code around it.
func page(state string) string {
	return `<html><script>var a = {};</script><script>var b = 1; window.__INITIAL_STATE__ = ` + state + `; window.other = {"}": "{"};</script></html>`
}

func shared(note string) string { return page(`{"noteData":{"data":{"noteData":` + note + `}}}`) }

func TestPostWithPictures(t *testing.T) {
	status, body, requests := get(page(`{
		"missing": undefined, "numbers": [NaN, Infinity, -Infinity],
		"noteData": {"data": {"commentData": {"commentCount": 3}, "noteData": {
			"noteId": "def", "time": 1756300000000, "type": "normal", "title": "undefined NaN Infinity -Infinity", "desc": "braces } and escaped \"quotes\" \\",
			"user": {"userId": "u1", "nickName": "名前 <b>", "avatar": "a.jpg"}, "tagList": [{"id": "t1", "name": "tag", "type": "topic"}, {"name": 5}],
			"interactInfo": {"likedCount": "1.2万", "collectedCount": 5, "shareCount": "", "niceCount": 0, "commentCount": "9"},
			"cover": {"fileId": "second", "url": "cover.jpg"},
			"imageList": [{"fileId": "first", "url": "1.jpg", "width": 1080, "height": 1440.5, "livePhoto": true},
				{"fileId": "second", "urlDefault": "2.jpg", "width": "720", "livePhoto": 0}, {"fileId": "second", "url": "", "urlPre": "3.jpg"}, {"width": 1}]
		}}}
	}`), "url", link)
	want := `{"status":"success","data":{"id":"def","uploaded":1756300000000,"type":"normal","title":"undefined NaN Infinity -Infinity","description":"braces } and escaped \"quotes\" \\",` +
		`"author":{"id":"u1","name":"名前 <b>","avatar":"a.jpg"},"tags":[{"id":"t1","name":"tag"},{"id":"","name":"5"}],"liked":"1.2万","saved":"5","share":"0","comments":3,"recommended":"0",` +
		`"cover":"2.jpg","images":[{"url":"1.jpg","width":1080,"height":1440.5,"livePhoto":true},{"url":"2.jpg","width":720,"height":0,"livePhoto":false},{"url":"3.jpg","width":0,"height":0,"livePhoto":false}],"video":null}}`
	if status != 200 || body != want {
		t.Errorf("answer = %d %s\nwant %s", status, body, want)
	}
	if len(requests) != 1 || requests[0].URL.String() != link || requests[0].Header.Get("Accept") != "text/html,application/xhtml+xml" || !strings.Contains(requests[0].Header.Get("User-Agent"), "Android 10; K") {
		t.Errorf("requests = %v", requests)
	}
}

func TestVideo(t *testing.T) {
	status, body, _ := get(shared(`{"noteId":"def","type":"video","cover":{"url":"cover.jpg"},"imageList":[{"url":"v.jpg"}],"video":{"media":{"stream":{`+
		`"h264":[{"masterUrl":"h264.mp4"}],"h266":{},"h265":[{"width":1},{"width":720,"height":1280,"videoBitrate":1000,"duration":10,"size":5000,"masterUrl":"h265.mp4"}]}}}}`), "url", link)
	want := `{"status":"success","data":{"id":"def","uploaded":0,"type":"video","title":"","description":"","author":{"id":"","name":"","avatar":""},"tags":[],"liked":"0","saved":"0","share":"0","comments":0,"recommended":"0",` +
		`"cover":"cover.jpg","images":[],"video":{"width":720,"height":1280,"bitrate":1000,"duration":10,"size":5000,"url":"h265.mp4"}}}`
	if status != 200 || body != want {
		t.Errorf("answer = %d %s\nwant %s", status, body, want)
	}
}

type result struct {
	ID       string
	Cover    *string
	Comments *float64
	Images   []struct{ URL string }
}

func read(t *testing.T, name, answer, link string) (found result) {
	t.Helper()
	status, body, _ := get(answer, "url", link)
	if err := json.Unmarshal([]byte(body), &struct{ Data *result }{&found}); err != nil || status != 200 {
		t.Fatalf("%s gave %d %s", name, status, body)
	}
	return found
}

func TestDesktopPages(t *testing.T) {
	const one, both = `{"note":{"noteDetailMap":{"abc":{"note":{"noteId":"abc","imageList":[{"urlDefault":"1.jpg"},{"urlPre":"2.jpg"}]}}}}}`,
		`{"note":{"noteDetailMap":{"abc":{"note":{"noteId":"wrong","imageList":[{"url":"wrong.jpg"}]}},"def":{"note":{"noteId":"right","imageList":[{"url":"right.jpg"}]}}}}}`
	for _, tt := range []struct{ name, state, link, id string }{
		{"the post in the link", both, link, "right"},
		{"the other link format", both, "https://www.xiaohongshu.com/discovery/item/def", "right"},
		{"the only post behind a short link", one, "http://xhslink.com/short", "abc"},
	} {
		if got := read(t, tt.name, page(tt.state), tt.link); got.ID != tt.id || *got.Cover != got.Images[0].URL {
			t.Errorf("%s gave %+v, want %s", tt.name, got, tt.id)
		}
	}
	const missing = "Xiaohongshu did not provide the post data. Try a current share link; the post may be unavailable or require login."
	expectFailure(t, page(both), "http://xhslink.com/short", 503, missing)
	expectFailure(t, page(one), link, 503, missing)
}

func TestCommentCounts(t *testing.T) {
	number := func(value float64) *float64 { return &value }
	for state, want := range map[string]*float64{
		`"commentData":{"commentCount":0},"noteData":{"interactInfo":{"commentCount":"4"}`:    number(0),
		`"commentData":{"commentCount":null},"noteData":{"interactInfo":{"commentCount":"4"}`: number(4),
		`"noteData":{"interactInfo":{"commentCount":" 12 "}`:                                  number(12),
		`"noteData":{"interactInfo":{"commentCount":""}`:                                      number(0),
		`"noteData":{"interactInfo":{"commentCount":"10+"}`:                                   nil,
		`"noteData":{"interactInfo":{"commentCount":"Infinity"}`:                              nil,
	} {
		got := read(t, state, page(`{"noteData":{"data":{`+state+`,"imageList":[{"url":"1.jpg"}]}}}}`), link).Comments
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("%s gave %v, want %v", state, got, want)
		}
	}
}

func expectFailure(t *testing.T, answer, link string, status int, message string) {
	t.Helper()
	got, body, _ := get(answer, "url", link)
	var failure struct{ Message string }
	if err := json.Unmarshal([]byte(body), &failure); err != nil || got != status || failure.Message != message {
		t.Errorf("%.120s gave %d %s, want %d %q", answer, got, body, status, message)
	}
}

func TestFailures(t *testing.T) {
	const (
		noPage  = "Xiaohongshu did not provide page data; the post may be unavailable or require login."
		noPost  = "Xiaohongshu did not provide the post data. Try a current share link; the post may be unavailable or require login."
		noMedia = "Xiaohongshu did not provide downloadable media for this post."
		broken  = "Failed to parse Xiaohongshu page data"
		partial = "Initial state is not a complete JSON object"
	)
	for _, tt := range []struct {
		answer  string
		status  int
		message string
	}{
		{"404", 500, "Internal Server Error"},
		{strings.Repeat("x", 5<<20+1), 500, "Internal Server Error"},
		{"https://example.com/private", 403, "Domain example.com is not allowed."},
		{"<html>login</html>", 503, noPage},
		{`{"code":-1}`, 503, noPage},
		{"<script>delete window.__INITIAL_STATE__</script>", 503, "Initial state assignment not found"},
		{`<script>window.__INITIAL_STATE__={"a":"}"</script>`, 503, partial},
		{"<script>window.__INITIAL_STATE__=undefined</script>", 503, partial},
		{page("{'a': 1}"), 503, broken},
		{page("load({})"), 503, broken},
		{page("{undefinedValue: 1}"), 503, broken},
		{page("{}"), 503, noPost},
		{page(`{"noteData":{"data":{}}}`), 503, noPost},
		{page(`{"note":{"noteDetailMap":{}}}`), 503, noPost},
		{shared("{}"), 503, noMedia},
		{shared(`{"noteId":"abc","imageList":[]}`), 503, noMedia},
		{shared(`{"noteId":"abc","type":"video","imageList":[{"url":"1.jpg"}]}`), 503, noMedia},
		{shared(`{"noteId":"abc","type":"video","video":{"media":{"stream":{"h264":[{"width":1}],"other":[{"masterUrl":"x"}]}}}}`), 503, noMedia},
	} {
		expectFailure(t, tt.answer, link, tt.status, tt.message)
	}
	for _, tt := range []struct {
		params  []string
		status  int
		message string
	}{
		{nil, 400, "URL is required"},
		{[]string{"url", "https://xiaohongshu.com:8080/post/1"}, 400, "URL credentials and non-standard ports are not allowed."},
		{[]string{"url", "https://example.com/"}, 403, "Domain example.com is not allowed."},
	} {
		if status, body, requests := get("", tt.params...); status != tt.status || !strings.Contains(body, tt.message) || len(requests) > 0 {
			t.Errorf("%q gave %d %s and %d requests, want %d %q", tt.params, status, body, len(requests), tt.status, tt.message)
		}
	}
}
