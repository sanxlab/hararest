package bilibili

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// provider stands in for Bilibili. An answer is a body, a status such as
// "412", or the address of a redirect; other paths do not exist.
type provider struct {
	session  string
	home     *homehelper.Helper
	answers  map[string]string // By path.
	requests []*http.Request
}

func (p *provider) answer(w http.ResponseWriter, r *http.Request) {
	p.requests = append(p.requests, r)
	answer, known := p.answers[r.URL.Path]
	if status, err := strconv.Atoi(answer); err == nil {
		w.WriteHeader(status)
	} else if strings.HasPrefix(answer, "http") {
		w.Header().Set("Location", answer)
		w.WriteHeader(http.StatusFound)
	} else if known {
		_, _ = io.WriteString(w, answer)
	} else {
		w.WriteHeader(http.StatusNotFound)
	}
}

type reply struct {
	status int
	body   string
}

// get sends a request through the checks of the app to the endpoint.
func (p *provider) get(path string, params ...string) reply {
	client := fakeweb.Web{"api.bilibili.com": p.answer, "www.bilibili.com": p.answer, "b23.tv": p.answer}.Client()
	if p.home == nil {
		p.home = homehelper.New(func(string) string { return "" })
	}
	server := web.NewServer(web.Group{
		Prefix: "/api/bilibili",
		Use:    []web.Middleware{web.ValidateQuery, web.PublicURL(client, "bilibili.com", "b23.tv", "bili2233.cn")},
		Routes: New(client, p.home, p.session).Routes(),
	})
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest("GET", "/api/bilibili"+path+"?"+netguard.Query(params...), nil))
	return reply{response.Code, response.Body.String()}
}

func (p *provider) expectAsked(t *testing.T, want ...string) {
	t.Helper()
	var asked []string
	for _, request := range p.requests {
		asked = append(asked, request.URL.String())
	}
	if !slices.Equal(asked, want) {
		t.Errorf("requests = %q, want %q", asked, want)
	}
}

func (r reply) expectFailure(t *testing.T, name string, status int, message string) {
	t.Helper()
	var failure struct{ Message string }
	if err := json.Unmarshal([]byte(r.body), &failure); err != nil || r.status != status || failure.Message != message {
		t.Errorf("%s gave %d %s, want %d %q", name, r.status, r.body, status, message)
	}
}

// data reads a successful answer.
func data[T any](t *testing.T, name string, r reply) T {
	t.Helper()
	var answer struct{ Data T }
	if err := json.Unmarshal([]byte(r.body), &answer); err != nil || r.status != 200 {
		t.Fatalf("%s gave %d %s, want a success (%v)", name, r.status, r.body, err)
	}
	return answer.Data
}

const (
	link = "https://www.bilibili.com/video/BV1Ak8Q6hECg/?share_source=copy_web&vd_source=example"

	viewPath, viewFallback = "/x/web-interface/wbi/view", "/x/web-interface/view"
	playPath, playFallback = "/x/player/playurl", "/x/player/wbi/playurl"

	view = `{"code":0,"message":"0","data":{"bvid":"BV1Ak8Q6hECg","aid":117159778918369,"title":"知更鸟","desc":"Description",` +
		`"pic":"https://i1.hdslb.com/cover.jpg","pubdate":1787717055,` +
		`"owner":{"mid":210752,"name":"Author","face":"https://i1.hdslb.com/avatar.jpg"},"pages":[` +
		`{"cid":41274311130,"page":1,"part":"Part 1","duration":124},{"cid":41274311131,"page":2,"part":"Part 2","duration":60}]}}`

	play = `{"code":0,"data":{"quality":64,"accept_quality":[80,64,32],"accept_description":["1080P","720P","480P"],"dash":{"video":[` +
		`{"id":32,"base_url":"https://cdn.bilivideo.com/480.m4s","mime_type":"video/mp4","width":852,"height":480,"bandwidth":600000,"codecs":"avc1"},` +
		`{"id":64,"baseUrl":"https://cdn.bilivideo.com/720.m4s","mimeType":"video/mp4","width":1280,"height":720,"bandwidth":1200000,` +
		`"backupUrl":["https://cdn.bilivideo.com/backup.m4s"]}],` +
		`"audio":[{"id":30280,"base_url":"https://cdn.bilivideo.com/audio.m4s","mime_type":"audio/mp4","bandwidth":192000}]}}}`

	details = `"id":"BV1Ak8Q6hECg","aid":117159778918369,"url":"https://www.bilibili.com/video/BV1Ak8Q6hECg/?p=1","title":"知更鸟",` +
		`"description":"Description","thumbnail":"https://i1.hdslb.com/cover.jpg",` +
		`"author":{"id":210752,"name":"Author","avatar":"https://i1.hdslb.com/avatar.jpg"},"uploaded":1787717055,` +
		`"duration":124,"page":1,"cid":41274311130,"pages":[{"cid":41274311130,"page":1,"title":"Part 1","duration":124},` +
		`{"cid":41274311131,"page":2,"title":"Part 2","duration":60}],"requestedQuality":80,`

	downloadHeaders = `"headers":{"Referer":"https://www.bilibili.com/","User-Agent":"Mozilla/5.0 (Windows NT 10.0; Win64; x64) ` +
		`AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"}`
)

func TestVideoWithSeparateStreams(t *testing.T) {
	provider := &provider{answers: map[string]string{viewPath: view, playPath: play}}
	got := provider.get("", "url", link)
	want := `{"status":"success","data":{` + details + `"availableQualities":[64,32],"format":"dash","requiresMerge":true,"media":[` +
		`{"type":"video","quality":64,"label":"720P","url":"https://cdn.bilivideo.com/720.m4s","backupUrls":["https://cdn.bilivideo.com/backup.m4s"],` +
		`"mimeType":"video/mp4","codecs":"","bandwidth":1200000,"width":1280,"height":720},` +
		`{"type":"video","quality":32,"label":"480P","url":"https://cdn.bilivideo.com/480.m4s","backupUrls":[],` +
		`"mimeType":"video/mp4","codecs":"avc1","bandwidth":600000,"width":852,"height":480},` +
		`{"type":"audio","quality":30280,"label":"192 kbps","url":"https://cdn.bilivideo.com/audio.m4s","backupUrls":[],` +
		`"mimeType":"audio/mp4","codecs":"","bandwidth":192000}],` + downloadHeaders + `}}`
	if got.status != 200 || got.body != want {
		t.Errorf("answer = %d %s\nwant %s", got.status, got.body, want)
	}
	provider.expectAsked(t, "https://api.bilibili.com/x/web-interface/wbi/view?bvid=BV1Ak8Q6hECg",
		"https://api.bilibili.com/x/player/playurl?bvid=BV1Ak8Q6hECg&cid=41274311130&qn=80&fnval=4048&fourk=1")
	for _, request := range provider.requests {
		header := request.Header
		if header.Get("Referer") != "https://www.bilibili.com/" || !strings.Contains(header.Get("User-Agent"), "Chrome/131") || header.Get("Cookie") != "" {
			t.Errorf("headers = %v", header)
		}
	}
}

func TestPartAndQuality(t *testing.T) {
	for _, tt := range []struct {
		path   string
		params []string
		asked  string
	}{
		{"", []string{"url", link + "&p=2", "quality", "720p"}, "bvid=BV1Ak8Q6hECg&cid=41274311131&qn=64&fnval=4048&fourk=1"},
		{"/download", []string{"url", link + "&p=1", "page", "2", "quality", "4K"}, "bvid=BV1Ak8Q6hECg&cid=41274311131&qn=120&fnval=4048&fourk=1"},
		{"", []string{"url", "https://m.bilibili.com/video/BV1Ak8Q6hECg?p=%32", "quality", "1080P60"}, "bvid=BV1Ak8Q6hECg&cid=41274311131&qn=116&fnval=4048&fourk=1"},
	} {
		provider := &provider{answers: map[string]string{viewPath: view, playPath: play}}
		got := data[struct {
			URL            string
			Page, Duration int
		}](t, tt.asked, provider.get(tt.path, tt.params...))
		if got.Page != 2 || got.Duration != 60 || got.URL != "https://www.bilibili.com/video/BV1Ak8Q6hECg/?p=2" {
			t.Errorf("%q gave %+v, want the second part", tt.params, got)
		}
		provider.expectAsked(t, "https://api.bilibili.com/x/web-interface/wbi/view?bvid=BV1Ak8Q6hECg", "https://api.bilibili.com/x/player/playurl?"+tt.asked)
	}
}

func TestOldVideoNumbers(t *testing.T) {
	provider := &provider{answers: map[string]string{viewPath: view, playPath: play}}
	provider.get("", "url", "https://www.bilibili.com/video/av117159778918369/")
	provider.expectAsked(t, "https://api.bilibili.com/x/web-interface/wbi/view?aid=117159778918369",
		"https://api.bilibili.com/x/player/playurl?bvid=BV1Ak8Q6hECg&cid=41274311130&qn=80&fnval=4048&fourk=1")
}

func TestLoginCookie(t *testing.T) {
	for session, want := range map[string]string{
		"test,secret/part+token=":             "test%2Csecret%2Fpart%2Btoken%3D",
		"test%2Csecret%2Fpart%2Btoken%3D":     "test%2Csecret%2Fpart%2Btoken%3D",
		"test%2csecret%2fpart%2btoken%3d":     "test%2Csecret%2Fpart%2Btoken%3D",
		"secret%raw":                          "secret%25raw",
		"secret%ff":                           "secret%25ff",
		"secret\r\nX-Injected: 1; other=1 é😀": "secret%0D%0AX-Injected%3A%201%3B%20other%3D1%20%C3%A9%F0%9F%98%80",
	} {
		provider := &provider{session: session, answers: map[string]string{viewPath: view, playPath: play}}
		got := provider.get("", "url", link)
		if got.status != 200 || strings.Contains(got.body, "secret") || strings.Contains(got.body, "Cookie") {
			t.Errorf("answer = %d %s, want a success without the cookie", got.status, got.body)
		}
		if len(provider.requests) != 2 {
			t.Errorf("%d requests, want 2", len(provider.requests))
		}
		for _, request := range provider.requests {
			if cookie := request.Header.Get("Cookie"); cookie != "SESSDATA="+want {
				t.Errorf("cookie = %s, want SESSDATA=%s", cookie, want)
			}
		}
	}
}

func TestShortLinkDoesNotGetTheLoginCookie(t *testing.T) {
	provider := &provider{session: "test,secret", answers: map[string]string{
		"/abc123": link + "&p=2", viewPath: view, playPath: play,
	}}
	if got := data[struct{ Page int }](t, "short link", provider.get("", "url", "https://b23.tv/abc123")); got.Page != 2 {
		t.Errorf("page = %d, want the one in the resolved link", got.Page)
	}
	var cookies []string
	for _, request := range provider.requests {
		cookies = append(cookies, request.URL.Host+" "+request.Header.Get("Cookie"))
	}
	if want := []string{"b23.tv ", "api.bilibili.com SESSDATA=test%2Csecret", "api.bilibili.com SESSDATA=test%2Csecret"}; !slices.Equal(cookies, want) {
		t.Errorf("cookies = %q, want %q", cookies, want)
	}
}

func TestShortLinkFailures(t *testing.T) {
	const useOther = "Use a bilibili.com/video/BV..., /video/av..., or /opus/... URL."
	for _, tt := range []struct {
		target  string
		status  int
		message string
	}{
		{"http://127.0.0.1/private", 403, "Domain 127.0.0.1 is not allowed."},
		{"https://example.com/video/BV1Ak8Q6hECg/", 403, "Domain example.com is not allowed."},
		{"404", 503, "Unable to resolve Bilibili short link."},
		{"<html>no redirect</html>", 400, useOther},
		{"https://www.bilibili.com/read/cv1", 400, useOther},
	} {
		provider := &provider{answers: map[string]string{"/abc123": tt.target, "/read/cv1": "<html></html>"}}
		provider.get("", "url", "https://b23.tv/abc123").expectFailure(t, tt.target, tt.status, tt.message)
	}
}

func TestRefusesInvalidRequests(t *testing.T) {
	const (
		quality = "Invalid quality. Choose 360p, 480p, 720p, 720p60, 1080p, 1080p60, 4k."
		page    = `Parameter "page" must be an integer between 1 and 10000.`
		other   = "Use a bilibili.com/video/BV..., /video/av..., or /opus/... URL."
	)
	for _, tt := range []struct {
		params  []string
		status  int
		message string
	}{
		{nil, 400, "URL is required."},
		{[]string{"url", link, "quality", "bad"}, 400, quality},
		{[]string{"url", link, "quality", "__proto__"}, 400, quality},
		{[]string{"url", link, "quality", "720p", "quality", "1080p"}, 400, `Parameter "quality" must be a non-empty string.`},
		{[]string{"url", link, "page", "0"}, 400, page},
		{[]string{"url", link, "page", "1.5"}, 400, page},
		{[]string{"url", link, "page", "abc"}, 400, page},
		{[]string{"url", link, "page", "10001"}, 400, page},
		{[]string{"url", link + "&p=0"}, 400, page},
		{[]string{"url", link + "&p="}, 400, page},
		{[]string{"url", link + "&p=1&p=2"}, 400, "Bilibili URL must contain only one p parameter."},
		{[]string{"url", link + "&p=1&p=2", "page", "1"}, 400, "Bilibili URL must contain only one p parameter."},
		{[]string{"url", "https://www.bilibili.com/video/BVbad"}, 400, other},
		{[]string{"url", "https://www.bilibili.com/video/av0"}, 400, other},
		{[]string{"url", "https://www.bilibili.com/bangumi/play/ep123"}, 400, other},
		{[]string{"url", "https://live.bilibili.com/123"}, 400, "Unsupported Bilibili domain."},
		{[]string{"url", "https://user:pass@www.bilibili.com/video/BV1Ak8Q6hECg/"}, 400, "URL credentials and non-standard ports are not allowed."},
		{[]string{"url", "https://www.bilibili.com:8080/video/BV1Ak8Q6hECg/"}, 400, "URL credentials and non-standard ports are not allowed."},
		{[]string{"url", "https://bilibili.com.evil.test/video/BV1Ak8Q6hECg/"}, 403, "Domain bilibili.com.evil.test is not allowed."},
	} {
		provider := &provider{}
		provider.get("", tt.params...).expectFailure(t, strings.Join(tt.params, " "), tt.status, tt.message)
		provider.expectAsked(t)
	}
}

func TestMissingPart(t *testing.T) {
	provider := &provider{answers: map[string]string{viewPath: view}}
	provider.get("", "url", link, "page", "3").expectFailure(t, "page 3", 400, "Requested Bilibili video page does not exist.")
	if len(provider.requests) != 1 {
		t.Errorf("%d requests, want only the one for the details", len(provider.requests))
	}
}

func TestTriesTheOtherEndpointWhenBlocked(t *testing.T) {
	for _, blocked := range []string{"412", `{"code":-352}`, `{"code":-412}`, `{"code":-509}`} {
		provider := &provider{answers: map[string]string{viewPath: blocked, viewFallback: view, playPath: blocked, playFallback: play}}
		data[any](t, blocked, provider.get("", "url", link))
		provider.expectAsked(t, "https://api.bilibili.com/x/web-interface/wbi/view?bvid=BV1Ak8Q6hECg", "https://api.bilibili.com/x/web-interface/view?bvid=BV1Ak8Q6hECg",
			"https://api.bilibili.com/x/player/playurl?bvid=BV1Ak8Q6hECg&cid=41274311130&qn=80&fnval=4048&fourk=1",
			"https://api.bilibili.com/x/player/wbi/playurl?bvid=BV1Ak8Q6hECg&cid=41274311130&qn=80&fnval=4048&fourk=1")
	}
}

func TestUpstreamFailures(t *testing.T) {
	for _, tt := range []struct {
		first, second string // Answers of the endpoint and of the one tried next.
		status        int
		message       string
		requests      int
	}{
		{`{"code":-404}`, "", 404, "Bilibili video was not found or is unavailable.", 1},
		{`{"code":62002,"data":null}`, "", 404, "Bilibili video was not found or is unavailable.", 1},
		{`{"code":-101}`, "", 503, "Bilibili requires a valid BILIBILI_SESSDATA login cookie.", 1},
		{`{"code":-400}`, "", 503, "Bilibili API rejected the request (code -400).", 1},
		{`{"code":-352}`, `{"code":-352}`, 503, "Bilibili API rejected the request (code -352).", 2},
		{"412", `{"code":-404}`, 404, "Bilibili video was not found or is unavailable.", 2},
		{"500", "302", 503, "Bilibili request failed or was blocked by upstream. Try again later.", 2},
		{"<html>blocked</html>", "", 503, "Invalid response from Bilibili.", 1},
		{"", "", 503, "Invalid response from Bilibili.", 1},
		{"[]", "", 503, "Invalid response from Bilibili.", 1},
		{"null", "", 503, "Invalid response from Bilibili.", 1},
		{`{"code":"0"}`, "", 503, "Invalid response from Bilibili.", 1},
		{view + view, "", 503, "Invalid response from Bilibili.", 1},
		{`{"code":0}`, "", 503, "Invalid media data from Bilibili.", 1},
		{`{"code":0,"data":[]}`, "", 503, "Invalid media data from Bilibili.", 1},
	} {
		provider := &provider{session: "secret", answers: map[string]string{viewPath: tt.first, viewFallback: tt.second}}
		provider.get("", "url", link).expectFailure(t, tt.first, tt.status, tt.message)
		if len(provider.requests) != tt.requests {
			t.Errorf("%s: %d requests, want %d", tt.first, len(provider.requests), tt.requests)
		}
	}
}

// Bilibili's answers are refused as a whole when one value is not what it
// promises: null, for example, is not the same as a value left out.
func TestChecksTheTypesInAnswers(t *testing.T) {
	const invalid = "Invalid media data from Bilibili."
	for _, tt := range []struct{ path, old, new, message string }{
		{viewPath, `"desc":"Description",`, ``, ""},
		{viewPath, `"pic":"https://i1.hdslb.com/cover.jpg","pubdate":1787717055,`, ``, ""},
		{viewPath, `,"face":"https://i1.hdslb.com/avatar.jpg"`, `,"level":6`, ""},
		{viewPath, `"desc":"Description"`, `"desc":null`, invalid},
		{viewPath, `"pubdate":1787717055`, `"pubdate":"1787717055"`, invalid},
		{viewPath, `"title":"知更鸟"`, `"title":1`, invalid},
		{viewPath, `"title":"知更鸟",`, ``, invalid},
		{viewPath, `"bvid":"BV1Ak8Q6hECg"`, `"bvid":"BV1Ak8Q6hEC/"`, invalid},
		{viewPath, `"aid":117159778918369`, `"aid":0`, invalid},
		{viewPath, `"aid":117159778918369`, `"aid":1.5`, invalid},
		{viewPath, `"aid":117159778918369`, `"aid":9007199254740992`, invalid},
		{viewPath, `"mid":210752,`, ``, invalid},
		{viewPath, `"owner":{"mid":210752,"name":"Author","face":"https://i1.hdslb.com/avatar.jpg"}`, `"owner":null`, invalid},
		{viewPath, `"cid":41274311131`, `"cid":-1`, invalid},
		{viewPath, `"part":"Part 2"`, `"part":null`, invalid},
		{viewPath, `"duration":60`, `"duration":"60"`, invalid},
		{viewPath, `{"cid":41274311131`, `null,{"cid":41274311131`, invalid},
		{playPath, `"quality":64,"accept_quality":[80,64,32],"accept_description":["1080P","720P","480P"]`, `"quality":64`, ""},
		{playPath, `"dash":{`, `"durl":[{"url":"x","order":1,"backup_url":null}],"dash":{`, ""},
		{playPath, `"dash":{`, `"durl":null,"dash":{`, invalid},
		{playPath, `"dash":{`, `"durl":[{"url":"x"}],"dash":{`, invalid},
		{playPath, `"dash":{`, `"durl":[{"url":"x","order":1,"backup_url":[1]}],"dash":{`, invalid},
		{playPath, `"dash":{`, `"durl":[{"url":"x","order":1,"size":null}],"dash":{`, invalid},
		{playPath, `"dash":{`, `"format":null,"dash":{`, invalid},
		{playPath, `"quality":64,"acc`, `"acc`, invalid},
		{playPath, `[80,64,32]`, `[80,"64",32]`, invalid},
		{playPath, `["1080P","720P","480P"]`, `["1080P",null]`, invalid},
		{playPath, `["1080P","720P","480P"]`, `null`, invalid},
		{playPath, `"id":32`, `"id":"32"`, invalid},
		{playPath, `"width":852`, `"width":null`, invalid},
		{playPath, `"width":852`, `"width":1e400`, invalid},
		{playPath, `"codecs":"avc1"`, `"codecs":7`, invalid},
		{playPath, `"backupUrl":["https://cdn.bilivideo.com/backup.m4s"]`, `"backupUrl":null`, invalid},
		{playPath, `"backupUrl":["https://cdn.bilivideo.com/backup.m4s"]`, `"backup_url":"https://cdn.bilivideo.com/backup.m4s"`, invalid},
		{playPath, `"bandwidth":192000`, `"bandwidth":192000,"height":"0"`, invalid},
	} {
		answers := map[string]string{viewPath: view, playPath: play}
		changed := strings.Replace(answers[tt.path], tt.old, tt.new, 1)
		if changed == answers[tt.path] {
			t.Fatalf("%s is not in the fixture", tt.old)
		}
		answers[tt.path] = changed
		got := (&provider{answers: answers}).get("", "url", link)
		if tt.message == "" {
			data[any](t, tt.new, got)
		} else {
			got.expectFailure(t, tt.new, 503, tt.message)
		}
	}
}

func TestValuesLeftOutAreEmpty(t *testing.T) {
	provider := &provider{answers: map[string]string{
		viewPath: `{"code":0,"data":{"bvid":"BV1Ak8Q6hECg","aid":1,"title":"T","owner":{"mid":90071992547409931,"name":"A"},"pages":[{"cid":2,"page":1,"part":"","duration":0.5}]}}`,
		playPath: `{"code":0,"data":{"quality":16,"durl":[{"order":0,"url":"https://cdn.bilivideo.com/a.flv"}]}}`,
	}}
	got := provider.get("", "url", link, "quality", "360p").body
	want := `{"status":"success","data":{"id":"BV1Ak8Q6hECg","aid":1,"url":"https://www.bilibili.com/video/BV1Ak8Q6hECg/?p=1","title":"T","description":"","thumbnail":"",` +
		`"author":{"id":90071992547409931,"name":"A","avatar":""},"uploaded":0,"duration":0.5,"page":1,"cid":2,"pages":[{"cid":2,"page":1,"title":"","duration":0.5}],` +
		`"requestedQuality":16,"availableQualities":[16],"format":"progressive","requiresMerge":false,` +
		`"media":[{"type":"muxed","quality":16,"label":"360p","url":"https://cdn.bilivideo.com/a.flv","backupUrls":[],"mimeType":"video/x-flv","codecs":"","bandwidth":0,"order":0}],` +
		downloadHeaders + `}}`
	if got != want {
		t.Errorf("answer = %s\nwant %s", got, want)
	}
}

func TestSegmentsPlayInOrder(t *testing.T) {
	provider := &provider{answers: map[string]string{viewPath: view, playPath: `{"code":0,"data":{"quality":32,"format":"flv480","durl":[` +
		`{"order":2,"url":"https://cdn.bilivideo.com/2.flv","size":200,"length":30050,"backup_url":["//cdn.bilivideo.com/b.flv","file:///etc/passwd"]},` +
		`{"order":1,"url":"https://cdn.bilivideo.com/1.flv","size":100,"length":94000,"backup_url":null}]}}`}}
	got := provider.get("", "url", link)
	want := `{"status":"success","data":{` + details + `"availableQualities":[32],"format":"progressive","requiresMerge":true,"media":[` +
		`{"type":"muxed","quality":32,"label":"480p","url":"https://cdn.bilivideo.com/1.flv","backupUrls":[],"mimeType":"video/x-flv","codecs":"","bandwidth":0,"size":100,"order":1,"duration":94},` +
		`{"type":"muxed","quality":32,"label":"480p","url":"https://cdn.bilivideo.com/2.flv","backupUrls":["https://cdn.bilivideo.com/b.flv"],"mimeType":"video/x-flv","codecs":"","bandwidth":0,"size":200,"order":2,"duration":30.05}],` +
		downloadHeaders + `}}`
	if got.status != 200 || got.body != want {
		t.Errorf("answer = %d %s\nwant %s", got.status, got.body, want)
	}
}

// streamList is the part of an answer about the files.
type streamList struct {
	Format             string
	RequiresMerge      bool
	AvailableQualities []int
	Media              []struct {
		Type, Label, URL, MimeType string
		Quality                    int
		BackupURLs                 []string
	}
}

func TestSingleFileNeedsNoMerge(t *testing.T) {
	provider := &provider{answers: map[string]string{viewPath: view, playPath: `{"code":0,"data":{"quality":127,"format":"mp4","dash":null,` +
		`"accept_quality":[127],"accept_description":[""],"durl":[{"order":1,"url":"https://cdn.bilivideo.com/video.mp4"}]}}`}}
	got := data[streamList](t, "one MP4", provider.get("", "url", link))
	if got.RequiresMerge || got.Format != "progressive" || got.Media[0].MimeType != "video/mp4" || got.Media[0].Label != "127" {
		t.Errorf("answer = %+v, want one MP4 file of quality 127", got)
	}
}

func TestSortsStreamsAndChecksTheirAddresses(t *testing.T) {
	provider := &provider{answers: map[string]string{viewPath: view, playPath: `{"code":0,"data":{"quality":80,"accept_quality":[80,112],"accept_description":["HD"],"dash":{"audio":[` +
		`{"id":30216,"baseUrl":"https://CDN.bilivideo.com:443/low.m4s","bandwidth":67500},` +
		`{"id":30280,"baseUrl":"https://cdn.bilivideo.com/high.m4s?a=b c&d='e'","bandwidth":130499}],"video":[` +
		`{"id":80,"baseUrl":"https://xy1.mcdn.bilivideo.cn:4483/slow.m4s?e=x&uparams=e,f","bandwidth":100,"backupUrl":[],"backup_url":["https://cdn.bilivideo.com/unused.m4s"]},` +
		`{"id":64,"baseUrl":"https://user:pass@cdn.bilivideo.com/credentials.m4s"},{"id":32,"baseUrl":"javascript:alert(1)"},{"id":32,"baseUrl":"https://"},{"id":32},` +
		`{"id":112,"baseUrl":"","base_url":"//cdn.bilivideo.com/best.m4s","backup_url":["ftp://cdn.bilivideo.com/x","http://cdn.bilivideo.com:80"],"bandwidth":50},` +
		`{"id":80,"baseUrl":"http://cdn.bilivideo.com/fast.m4s","bandwidth":300},{"id":80,"baseUrl":"http://cdn.bilivideo.com/same.m4s","bandwidth":300}]}}}`}}
	got := data[streamList](t, "many streams", provider.get("", "url", link))
	var lines []string
	for _, item := range got.Media {
		lines = append(lines, strings.Join(append([]string{item.Type, strconv.Itoa(item.Quality), item.Label, item.MimeType, item.URL}, item.BackupURLs...), " "))
	}
	want := []string{
		"video 112 112 video/mp4 https://cdn.bilivideo.com/best.m4s http://cdn.bilivideo.com/",
		"video 80 HD video/mp4 http://cdn.bilivideo.com/fast.m4s",
		"video 80 HD video/mp4 http://cdn.bilivideo.com/same.m4s",
		"video 80 HD video/mp4 https://xy1.mcdn.bilivideo.cn:4483/slow.m4s?e=x&uparams=e,f",
		"audio 30280 130 kbps audio/mp4 https://cdn.bilivideo.com/high.m4s?a=b%20c&d=%27e%27",
		"audio 30216 68 kbps audio/mp4 https://cdn.bilivideo.com/low.m4s",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("media =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Equal(got.AvailableQualities, []int{112, 80}) {
		t.Errorf("availableQualities = %v, want each quality once", got.AvailableQualities)
	}
}

func TestNothingToPlay(t *testing.T) {
	const nothing = "Bilibili returned no playable media. Login or regional access may be required."
	for answer, message := range map[string]string{
		`{"quality":80,"dash":{"video":[],"audio":null}}`:                                             nothing,
		`{"quality":80,"dash":{"video":[{"id":80,"base_url":"javascript:alert(1)"}]}}`:                nothing,
		`{"quality":80,"dash":{"audio":[{"id":30280,"base_url":"https://cdn.bilivideo.com/a.m4s"}]}}`: nothing,
		`{"quality":80,"durl":[]}`:                                       nothing,
		`{"quality":80,"durl":[{"order":1,"url":"file:///etc/passwd"}]}`: "Invalid Bilibili media URL.",
		`{"quality":80,"dash":"invalid"}`:                                "Invalid media data from Bilibili.",
	} {
		provider := &provider{answers: map[string]string{viewPath: view, playPath: `{"code":0,"data":` + answer + `}`}}
		provider.get("", "url", link).expectFailure(t, answer, 503, message)
	}
}
