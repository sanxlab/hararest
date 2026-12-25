package pinterest

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const (
	pinPage    = "/pin/123/"
	searchPath = "/resource/BaseSearchResource/get/"
	userPath   = "/resource/UserResource/get/"
	pinsPath   = "/resource/UserPinsResource/get/"
)

// provider stands in for Pinterest. It answers a path with a body, a status such
// as "404", or a redirect to an address, and remembers what it was asked.
type provider struct {
	answers  map[string]string
	requests []*http.Request
}

func (p *provider) answer(w http.ResponseWriter, r *http.Request) {
	p.requests = append(p.requests, r)
	answer, ok := p.answers[r.URL.Path]
	if !ok {
		answer = "404"
	}
	if status, err := strconv.Atoi(answer); err == nil {
		w.WriteHeader(status)
	} else if strings.HasPrefix(answer, "https:") {
		w.Header().Set("Location", answer)
		w.WriteHeader(http.StatusFound)
	} else {
		_, _ = io.WriteString(w, answer)
	}
}

// get asks an endpoint, which may use the answers of the provider.
func (p *provider) get(path string, params ...string) (status int, body string) {
	client := fakeweb.Web{"www.pinterest.com": p.answer, "pinterest.com": p.answer, "pin.it": p.answer}.Client()
	server := web.NewServer(web.Group{
		Prefix: "/api/pinterest",
		Use:    []web.Middleware{web.ValidateQuery, web.PublicURL(client, "pinterest.com", "pin.it")},
		Routes: New(client).Routes(),
	})
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest("GET", "/api/pinterest"+path+"?"+netguard.Query(params...), nil))
	return response.Code, response.Body.String()
}

func expect(t *testing.T, name string, status int, body, want string) {
	t.Helper()
	if status != 200 || body != `{"success":true,"data":`+want+`}` {
		t.Errorf("%s gave %d %s\nwant %s", name, status, body, want)
	}
}

func expectFailure(t *testing.T, name string, status int, body string, wantStatus int, message string) {
	t.Helper()
	var failure struct{ Message string }
	if err := json.Unmarshal([]byte(body), &failure); err != nil || status != wantStatus || failure.Message != message {
		t.Errorf("%s gave %d %s, want %d %q", name, status, body, wantStatus, message)
	}
}

// relay is the page of a pin.
func relay(pin string) string {
	return `<html><script>var a = 1;</script><script>window.__PWS_RELAY_REGISTER_COMPLETED_REQUEST__("other-query",{"data":{"otherQuery":{}}});</script>
		<script>window.__PWS_RELAY_REGISTER_COMPLETED_REQUEST__("%7B%22queryID%22%3A%22test%22%7D",{"data":{"v3GetPinQueryv2":{"data":` + pin + `}}});</script>
		<script>window.__PWS_RELAY_REGISTER_COMPLETED_REQUEST__("later",{"data":{"v3GetPinQuery":{"data":{"title":"later pin","images_orig":{"url":"later.jpg"}}}}});</script></html>`
}

func TestDownload(t *testing.T) {
	for _, tt := range []struct{ name, page, want string }{
		{
			"a video",
			`<script>window.__PWS_RELAY_REGISTER_COMPLETED_REQUEST({"data":{"v3GetPinQuery":{"data":{"title":"Pin","images_orig":{"url":"still.jpg"},"videos":{"videoUrls":` +
				`{"b":{"url":"https://cdn.example.com/list.m3u8"},"a":null,"z":{"url":"https://cdn.example.com/video.MP4?token=1&b=2"},"c":{"url":"https://cdn.example.com/other.mp4"}}}}}}});</script>`,
			`{"title":"Pin","description":"","author":"","url":"https://cdn.example.com/video.MP4?token=1&b=2","type":"video"}`,
		},
		{
			"an image",
			relay(`{"title":"Landscape","closeupDescription":"","closeupUnifiedDescription":" <b>sea</b> ","gridDescription":"grid","images_orig":{"url":"https://i.pinimg.com/originals/test.jpg"},"videos":null,"originPinner":{"username":"artist"},"pinner":{"fullName":"Saver"}}`),
			`{"title":"Landscape","description":" <b>sea</b> ","author":"artist","url":"https://i.pinimg.com/originals/test.jpg","type":"image"}`,
		},
		{
			"a small image",
			relay(`{"title":5,"gridTitle":"Grid","gridDescription":"grid","description":"last","images_474x":{"url":"https://i.pinimg.com/474x/474x.jpg"},"images_236x":{"url":"236.jpg"},"videos":{"videoUrls":{"a":{"url":"x.m3u8"}}},"closeupUnifiedAttribution":{"fullName":"Name","username":"name"},"pinner":{"username":"saver"}}`),
			`{"title":"Grid","description":"grid","author":"Name","url":"https://i.pinimg.com/originals/474x.jpg","type":"image"}`,
		},
	} {
		pinterest := &provider{answers: map[string]string{"/abc": "https://www.pinterest.com" + pinPage, pinPage: tt.page}}
		status, body := pinterest.get("", "url", "https://pin.it/abc")
		expect(t, tt.name, status, body, tt.want)
		if len(pinterest.requests) != 2 || pinterest.requests[1].URL.String() != "https://www.pinterest.com"+pinPage || pinterest.requests[1].UserAgent() != "Mozilla/5.0" {
			t.Errorf("%s: requests = %v", tt.name, pinterest.requests)
		}
	}
}

// Pinterest leaves the query out of about every third page. The pin is then in
// the state that the page starts with, under other names.
func TestDownloadFromTheState(t *testing.T) {
	const other = `"9":{"id":"9","title":"another pin","images":{"orig":{"url":"other.jpg"}}}`
	page := func(id, pin string) string {
		return `<html><script>window.__PWS_RELAY_REGISTER_COMPLETED_REQUEST__=function(t,n){};</script>` +
			`<script id="__PWS_INITIAL_PROPS__" type="application/json">{"otaData":{},"initialReduxState":{"pins":{` + other + `,"` + id + `":` + pin + `}}}</script></html>`
	}
	for _, tt := range []struct{ name, path, id, pin, want string }{
		{
			"an image", pinPage, "123",
			`{"title":"","grid_title":"Grid","closeup_description":null,"closeup_unified_description":"Unified","grid_description":"grid","images":{"236x":{"url":"236.jpg"},"orig":{"url":"https://i.pinimg.com/originals/a.jpg"}},"videos":null,"origin_pinner":null,"pinner":{"full_name":"Saver","username":"saver"}}`,
			`{"title":"Grid","description":"Unified","author":"Saver","url":"https://i.pinimg.com/originals/a.jpg","type":"image"}`,
		},
		{
			"a video", "/pin/a-title--with-dashes--123/", "123",
			`{"title":"Pin","description":"last","images":{"736x":{"url":"still.jpg"}},"videos":{"video_list":{"V_HLSV4":{"url":"list.m3u8"},"V_720P":{"url":"https://v1.pinimg.com/720p.mp4"},"V_EXP7":{"url":"https://v1.pinimg.com/exp7.mp4"}}},"closeup_unified_attribution":{"username":"artist"},"pinner":{"full_name":"Saver"}}`,
			`{"title":"Pin","description":"last","author":"artist","url":"https://v1.pinimg.com/720p.mp4","type":"video"}`,
		},
		{
			"a small image", "/pin/123/sent/", "123",
			`{"images":{"236x":{"url":"236.jpg"},"736x":{"url":"https://i.pinimg.com/736x/a.jpg"}}}`,
			`{"title":"","description":"","author":"","url":"https://i.pinimg.com/originals/a.jpg","type":"image"}`,
		},
	} {
		status, body := (&provider{answers: map[string]string{tt.path: page(tt.id, tt.pin)}}).get("", "url", "https://www.pinterest.com"+tt.path)
		expect(t, tt.name, status, body, tt.want)
	}
	for name, page := range map[string]string{
		"a page without the pin": page("1234", `{"images":{"orig":{"url":"1234.jpg"}}}`),
		"a removed pin":          page("123", "null"),
		"a broken state":         `<script id="__PWS_INITIAL_PROPS__" type="application/json">{"initialReduxState":{"pins":{"123":</script>`,
	} {
		status, body := (&provider{answers: map[string]string{pinPage: page}}).get("", "url", "https://www.pinterest.com"+pinPage)
		expectFailure(t, name, status, body, 503, "Could not find Pinterest pin data")
	}
}

func TestDownloadFailures(t *testing.T) {
	const noPin, internal = "Could not find Pinterest pin data", "Internal Server Error"
	for _, tt := range []struct {
		page    string
		status  int
		message string
	}{
		{"404", 500, internal},
		{"<html>login</html>", 503, noPin},
		{relay("null"), 200, ""},
		{strings.Replace(relay("{}"), "queryID", `"`, 1), 200, ""},
		{relay(`{"title":"no media"}`), 500, internal},
		{relay(`{"images_orig":{},"images_736x":{"url":"736.jpg"}}`), 500, internal},
		{`<script>window.__PWS_RELAY_REGISTER_COMPLETED_REQUEST__("a", load());</script>`, 503, noPin},
		{`<script>window.__PWS_RELAY_REGISTER_COMPLETED_REQUEST__({"data":{"v3GetPinQuery":{"data":{"images_orig":{"url":"1.jpg"}}}}}); other();</script>`, 503, noPin},
		{"https://example.com/private", 403, "Domain example.com is not allowed."},
	} {
		status, body := (&provider{answers: map[string]string{pinPage: tt.page}}).get("", "url", "https://www.pinterest.com"+pinPage)
		if tt.status == 200 { // The page's next pin answers instead.
			expect(t, tt.page, status, body, `{"title":"later pin","description":"","author":"","url":"later.jpg","type":"image"}`)
		} else {
			expectFailure(t, tt.page, status, body, tt.status, tt.message)
		}
	}

	loop := &provider{answers: map[string]string{"/loop": "https://pin.it/loop"}}
	status, body := loop.get("", "url", "https://pin.it/loop")
	expectFailure(t, "a redirect loop", status, body, 503, "Too many upstream redirects.")
	if len(loop.requests) != 6 {
		t.Errorf("a redirect loop took %d requests, want 6", len(loop.requests))
	}
}

func TestMissingParameters(t *testing.T) {
	for _, tt := range []struct {
		path    string
		params  []string
		message string
	}{
		{"", nil, "URL is required"},
		{"/search", nil, "Search query (q) is required"},
		{"/user", []string{"limit", "5"}, "Pinterest username or profile URL (username / url) is required"},
	} {
		pinterest := &provider{}
		status, body := pinterest.get(tt.path, tt.params...)
		expectFailure(t, tt.path, status, body, 400, tt.message)
		if len(pinterest.requests) > 0 {
			t.Errorf("%s asked the provider", tt.path)
		}
	}
	if status, _ := (&provider{}).get("/search", "q", " "); status != 400 {
		t.Errorf("a blank search gave %d, want 400", status)
	}
}

// expectAsked checks a request to Pinterest's API.
func expectAsked(t *testing.T, r *http.Request, path, handler, source, data string) {
	t.Helper()
	query := r.URL.Query()
	if r.URL.Host != "www.pinterest.com" || r.URL.Path != path || query.Get("source_url") != source || query.Get("data") != data {
		t.Errorf("asked %s, want %s with %s and %s", r.URL, path, source, data)
	}
	if clock, err := strconv.ParseInt(query.Get("_"), 10, 64); err != nil || time.Since(time.UnixMilli(clock)).Abs() > time.Minute {
		t.Errorf("_ = %s, want the time", query.Get("_"))
	}
	if r.Header.Get("X-Pinterest-Pws-Handler") != handler || r.UserAgent() != "Mozilla/5.0" {
		t.Errorf("headers = %v, want the handler %s", r.Header, handler)
	}
}

func TestSearch(t *testing.T) {
	pinterest := &provider{answers: map[string]string{searchPath: `{"resource_response":{"status":"success","data":{"results":[
		{"id":"1","description":"Cute <cat>","alt_text":"alt","images":{"236x":{"url":"small.jpg"},"orig":{"url":"https://i.pinimg.com/originals/1.jpg","width":5}},"native_creator":{"full_name":"Creator","username":"creator"},"pinner":{"full_name":"Pinner"}},
		{"id":"2","description":null,"auto_alt_text":"auto","images":{"orig":{"url":"2.jpg"}},"native_creator":null,"pinner":{"full_name":"","username":"pinner"}},
		{"id":"3","description":" ","images":{"orig":{"url":"3.jpg"}}},
		{"id":4,"images":{"orig":{"url":"4.jpg"}}},{"id":"5","images":{"736x":{"url":"5.jpg"}}},{"id":"6"},null,"text"]}}}`}}
	status, body := pinterest.get("/search", "q", `cat & "dog"`)
	expect(t, "a search", status, body, `{"results":[{"id":"1","title":"Cute <cat>","images":["https://i.pinimg.com/originals/1.jpg"],"author":"Creator","link":"https://pinterest.com/pin/1"},`+
		`{"id":"2","title":"auto","images":["2.jpg"],"author":"pinner","link":"https://pinterest.com/pin/2"},{"id":"3","title":" ","images":["3.jpg"],"author":"","link":"https://pinterest.com/pin/3"}]}`)
	expectAsked(t, pinterest.requests[0], searchPath, "www/search/[scope].js", "/search/pins/?q=cat%20%26%20%22dog%22",
		`{"options":{"query":"cat & \"dog\"","page_size":10,"scope":"pins","source_url":"/search/pins/?q=cat%20%26%20%22dog%22"},"context":{}}`)

	for _, answer := range []string{"<html>login</html>", "", "[]", `{"resource_response":null}`, `{"resource_response":{"data":{"results":null}}}`} {
		status, body := (&provider{answers: map[string]string{searchPath: answer}}).get("/search", "q", "cat")
		expect(t, "the answer "+answer, status, body, `{"results":[]}`)
	}
	for _, answer := range []string{"403", "https://www.pinterest.com/login"} {
		status, body := (&provider{answers: map[string]string{searchPath: answer}}).get("/search", "q", "cat")
		expectFailure(t, "the answer "+answer, status, body, 500, "Internal Server Error")
	}
}

// answer wraps what the API found.
func answer(data string) string { return `{"resource_response":{"data":` + data + `}}` }

// items are count pins that the API found.
func items(count int) string {
	pins := make([]string, count)
	for i := range pins {
		pins[i] = fmt.Sprintf(`{"id":"%d","description":"d","images":{"orig":{"url":"%d.jpg"}}}`, i, i)
	}
	return "[" + strings.Join(pins, ",") + "]"
}

func TestUser(t *testing.T) {
	pinterest := &provider{answers: map[string]string{
		userPath: answer(`{"username":"designpro","full_name":"Design Pro","about":"UI/UX & <art>","image_xlarge_url":"","image_large_url":"large.jpg","image_medium_url":"medium.jpg","follower_count":1500,"following_count":0,"pin_count":"many","board_count":12}`),
		pinsPath: answer(`[{"id":"1","grid_title":"Grid","title":"Title","images":{"orig":{"url":"1.jpg"},"736x":{"url":"736.jpg"}},"pinner":{"full_name":"Other"}},
			{"id":"2","grid_title":"","title":"Title","images":{"736x":{"url":"2.jpg"}}},{"id":"3","alt_text":"Alt","images":{"orig":{},"736x":{"url":"3.jpg"}}},{"images":{"orig":{"url":"4.jpg"}}}]`),
	}}
	status, body := pinterest.get("/user", "username", "@designpro")
	expect(t, "a user", status, body, `{"user":{"username":"designpro","fullName":"Design Pro","bio":"UI/UX & <art>","avatar":"large.jpg","followers":1500,"following":0,"boardsCount":12},`+
		`"pins":[{"id":"1","title":"Grid","images":["1.jpg"],"author":"Other","link":"https://pinterest.com/pin/1"},{"id":"2","title":"Title","images":["2.jpg"],"author":"designpro","link":"https://pinterest.com/pin/2"}]}`)
	if len(pinterest.requests) != 2 {
		t.Fatalf("%d requests, want 2", len(pinterest.requests))
	}
	expectAsked(t, pinterest.requests[0], userPath, "www/[username].js", "/designpro/", `{"options":{"username":"designpro"},"context":{}}`)
	expectAsked(t, pinterest.requests[1], pinsPath, "www/[username]/[slug].js", "/designpro/", `{"options":{"username":"designpro","page_size":15},"context":{}}`)

	status, body = (&provider{answers: map[string]string{userPath: "<html>", pinsPath: answer(`{"results":[]}`)}}).get("/user", "q", "someone")
	expect(t, "an unknown user", status, body, `{"user":{"username":"someone","fullName":"someone"},"pins":[]}`)

	status, body = (&provider{answers: map[string]string{pinsPath: answer(items(3)), searchPath: answer(items(3))}}).get("/user", "user", "someone")
	expectFailure(t, "a failing profile", status, body, 500, "Internal Server Error")
}

func TestPinsOfUser(t *testing.T) {
	found, unusable := answer(`{"results":`+items(12)+`}`), answer(`[{"id":"1"}]`)
	for _, tt := range []struct {
		name, pins, search string
		want               int
	}{
		{"a list", answer(items(20)), found, 15},
		{"results", answer(`{"results":` + items(20) + `}`), found, 15},
		{"pins without pictures", unusable, found, 0},
		{"no pins", answer("[]"), found, 10},
		{"a failure", "403", found, 10},
		{"no answer to use", "<html>", found, 10},
		{"no pins anywhere", answer("[]"), answer(`{"results":[]}`), 0},
		{"two failures", "500", "500", 0},
	} {
		status, body := (&provider{answers: map[string]string{userPath: answer(`{"username":"Name"}`), pinsPath: tt.pins, searchPath: tt.search}}).get("/user", "username", "someone")
		var result struct {
			Data struct {
				User struct{ Username, FullName string }
				Pins []json.RawMessage
			}
		}
		if err := json.Unmarshal([]byte(body), &result); err != nil || status != 200 || result.Data.Pins == nil || len(result.Data.Pins) != tt.want || result.Data.User.FullName != "Name" {
			t.Errorf("%s gave %d %s, want %d pins", tt.name, status, body, tt.want)
		}
	}
}

func TestUsernames(t *testing.T) {
	for _, tt := range []struct{ param, value, want string }{
		{"username", "johndoe", "johndoe"},
		{"username", " @john_doe-1.x/ ", "john_doe-1.x"},
		{"user", "https://www.pinterest.com/johndoe/", "johndoe"},
		{"url", "https://id.pinterest.com/johndoe", "johndoe"},
		{"q", "pinterest.com/@johndoe/board?a=b", "johndoe"},
		{"q", "http://WWW.Pinterest.com//johndoe", "johndoe"},
		{"q", "pinterest.com/caf%C3%A9", "caf%C3%A9"},
		{"q", "pinterest.com", "pinterest.com"},
		{"q", "pinterest.com/pin/123", ""},
		{"q", "https://example.com/johndoe", ""},
		{"q", "john doe", ""},
		{"q", "@", ""},
	} {
		pinterest := &provider{answers: map[string]string{userPath: answer("{}"), pinsPath: "[]"}}
		status, body := pinterest.get("/user", tt.param, tt.value)
		if tt.want == "" {
			expectFailure(t, tt.value, status, body, 400, "Invalid Pinterest username format")
			continue
		}
		if status != 200 || !slices.ContainsFunc(pinterest.requests, func(r *http.Request) bool { return r.URL.Query().Get("source_url") == "/"+tt.want+"/" }) {
			t.Errorf("%s=%s gave %d %s, want the user %s", tt.param, tt.value, status, body, tt.want)
		}
	}
	first := &provider{answers: map[string]string{userPath: answer("{}")}}
	if first.get("/user", "q", "last", "user", "third", "username", "first"); !strings.Contains(first.requests[0].URL.RawQuery, "first") {
		t.Errorf("asked for %s, want the username", first.requests[0].URL)
	}
}
