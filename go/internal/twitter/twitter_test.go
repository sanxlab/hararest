package twitter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const (
	tweet       = "https://x.com/user/status/123"
	mediaFound  = `{"status":"ok","data":"<a href='https://video.twimg.com/123.mp4'>Download MP4 (720p)</a>"}`
	unreachable = `{"status":"error","message":"Unable to contact the Twitter download provider. Try again later."}`
	blocked     = `{"status":"error","message":"Blocked by Cloudflare challenge while scraping."}`
	internal    = `{"status":"error","message":"Internal Server Error"}`
)

// reply is one answer of SaveTwitter: a page, or a redirect to an address.
type reply struct {
	status   int // 0 means 200.
	body     string
	location string
	cookies  []string
}

// provider stands in for SaveTwitter and answers requests in their order.
type provider struct {
	replies []reply
	asked   []string // Method, address, cookies and form of every request.
	headers []http.Header
}

func (p *provider) internet() fakeweb.Web {
	answer := func(w http.ResponseWriter, r *http.Request) {
		form, _ := io.ReadAll(r.Body)
		p.asked = append(p.asked, strings.TrimSpace(fmt.Sprintf("%s https://%s%s [%s] %s", r.Method, r.Host, r.URL.RequestURI(), strings.Join(r.Header["Cookie"], "|"), form)))
		p.headers = append(p.headers, r.Header)
		if len(p.asked) > len(p.replies) {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		reply := p.replies[len(p.asked)-1]
		for _, cookie := range reply.cookies {
			w.Header().Add("Set-Cookie", cookie)
		}
		if reply.location != "" {
			w.Header().Set("Location", reply.location)
		}
		if reply.status != 0 {
			w.WriteHeader(reply.status)
		}
		_, _ = io.WriteString(w, reply.body)
	}
	return fakeweb.Web{"savetwitter.net": answer, "attacker.example": answer, "127.0.0.1": answer}
}

// server mounts the routes like the app does.
func server(internet fakeweb.Web) http.Handler {
	client := internet.Client()
	return web.NewServer(web.Group{
		Prefix: "/api/twitter",
		Use:    []web.Middleware{web.ValidateQuery, web.PublicURL(client, "twitter.com", "x.com")},
		Routes: New(client).Routes(),
	})
}

func ask(t *testing.T, handler http.Handler, query string) (status int, body string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), "GET", "/api/twitter/download"+query, nil))
	return recorder.Code, recorder.Body.String()
}

func (p *provider) get(t *testing.T, address string) (status int, body string) {
	t.Helper()
	return ask(t, server(p.internet()), "?url="+url.QueryEscape(address))
}

func TestParameters(t *testing.T) {
	fake := &provider{}
	for query, want := range map[string]struct {
		status  int
		message string
	}{
		"":                             {400, "URL is required"},
		"?url=%20":                     {400, `Parameter \"url\" must be a non-empty string.`},
		"?url=https://google.com/test": {403, "Domain google.com is not allowed."},
	} {
		status, body := ask(t, server(fake.internet()), query)
		if want.message = `{"status":"fail","message":"` + want.message + `"}`; status != want.status || body != want.message || fake.asked != nil {
			t.Errorf("%q gave %d %s after %q, want %d %s", query, status, body, fake.asked, want.status, want.message)
		}
	}
}

func TestDownload(t *testing.T) {
	fake := &provider{replies: []reply{
		{body: `<script>var k_url_search = "/api/ajaxSearch?v=a b"; k_lang='id';</script>
			<input name="cf-turnstile-response" value=" token&amp;value " /><input name="cf-turnstile-response" value="other" />`},
		{body: `{"status":"ok","data":"<div><a href='https://video.twimg.com/ext_tw_video/123.mp4?a=1&amp;b=2'>Download MP4 (720p)</a></div>"}`},
	}}
	status, body := fake.get(t, " HTTPS://X.com:443/user/status/123?s=20&t=a b\u00a0")
	want := `{"status":"success","data":{"status":"ok","input_url":"https://x.com/user/status/123?s=20&t=a%20b","search_url":"https://savetwitter.net/api/ajaxSearch?v=a%20b","media_links":[` +
		`{"label":"Download MP4 (720p)","quality":"720p","media_type":"video","url":"https://video.twimg.com/ext_tw_video/123.mp4?a=1&b=2"}]}}`
	if status != 200 || body != want {
		t.Errorf("got  %d %s\nwant     %s", status, body, want)
	}
	if want := []string{
		"GET https://savetwitter.net/en4 []",
		"POST https://savetwitter.net/api/ajaxSearch?v=a%20b [] q=https%3A%2F%2Fx.com%2Fuser%2Fstatus%2F123%3Fs%3D20%26t%3Da%2520b&lang=id&cftoken=token%26value",
	}; !slices.Equal(fake.asked, want) {
		t.Fatalf("asked %q, want %q", fake.asked, want)
	}
	common := map[string]string{
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/137.0.0.0 Safari/537.36",
		"Accept":     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
	}
	search := map[string]string{
		"Origin": "https://savetwitter.net", "Referer": "https://savetwitter.net/en4",
		"Content-Type": "application/x-www-form-urlencoded", "X-Requested-With": "XMLHttpRequest",
	}
	for name, value := range common {
		if fake.headers[0].Get(name) != value || fake.headers[1].Get(name) != value {
			t.Errorf("%s is %q and %q, want %q", name, fake.headers[0].Get(name), fake.headers[1].Get(name), value)
		}
	}
	for name, value := range search {
		if fake.headers[0].Get(name) != "" || fake.headers[1].Get(name) != value {
			t.Errorf("%s is %q and %q, want nothing and %q", name, fake.headers[0].Get(name), fake.headers[1].Get(name), value)
		}
	}
}

func TestCookies(t *testing.T) {
	fake := &provider{replies: []reply{
		{status: 302, location: "/en5", cookies: []string{"session=first; Path=/; Secure; HttpOnly", "page=1; Path=/en5", `quoted="a b"; Path=/api`}},
		{cookies: []string{"session=second; Path=/; Secure", "other=x; Domain=attacker.example", "gone=1; Max-Age=0", "nonsense"}},
		{body: mediaFound, cookies: []string{"late=1"}},
		{}, {body: mediaFound},
	}}
	handler := server(fake.internet())
	for range 2 { // The second download starts without cookies.
		if status, body := ask(t, handler, "?url="+tweet); status != 200 {
			t.Errorf("got %d %s", status, body)
		}
	}
	const search = "q=https%3A%2F%2Fx.com%2Fuser%2Fstatus%2F123&lang=en&cftoken="
	if want := []string{
		"GET https://savetwitter.net/en4 []",
		"GET https://savetwitter.net/en5 [page=1; session=first]",
		`POST https://savetwitter.net/api/ajaxSearch [quoted="a b"; session=second] ` + search,
		"GET https://savetwitter.net/en4 []",
		"POST https://savetwitter.net/api/ajaxSearch [] " + search,
	}; !slices.Equal(fake.asked, want) {
		t.Errorf("asked %q\nwant  %q", fake.asked, want)
	}
}

func TestParallelDownloads(t *testing.T) {
	handler := server(fakeweb.Web{"savetwitter.net": func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, mediaFound)
		}
	}})
	var downloads sync.WaitGroup
	for range 4 {
		downloads.Go(func() {
			if status, body := ask(t, handler, "?url="+tweet); status != 200 {
				t.Errorf("got %d %s", status, body)
			}
		})
	}
	downloads.Wait()
}

func TestStaysOnTheProvider(t *testing.T) {
	refused := func(message string) string { return `{"status":"error","message":"` + message + `"}` }
	const invalid, redirect, endpoint = "SaveTwitter returned an invalid endpoint.", "SaveTwitter returned an unexpected redirect.", "SaveTwitter returned an invalid search endpoint."
	page := func(address string) reply { return reply{body: "k_url_search = '" + address + "'"} }
	moved := reply{status: 301, location: "/again"}
	for name, tt := range map[string]struct {
		replies []reply
		asked   int
		body    string
	}{
		"to a private address":   {[]reply{{status: 302, location: "http://127.0.0.1/private"}}, 1, refused(invalid)},
		"to another host":        {[]reply{{status: 303, location: "https://attacker.example/collect"}}, 1, refused(invalid)},
		"with a password":        {[]reply{{status: 307, location: "https://user:secret@savetwitter.net/en5"}}, 1, refused(invalid)},
		"without encryption":     {[]reply{{status: 308, location: "http://savetwitter.net/en5"}}, 1, refused(invalid)},
		"to nowhere":             {[]reply{{status: 302}}, 1, refused(redirect)},
		"to nonsense":            {[]reply{{status: 302, location: "http://[/"}}, 1, unreachable},
		"too often":              {[]reply{moved, moved, moved, moved, {}}, 4, refused("Too many SaveTwitter redirects.")},
		"in another way":         {[]reply{{status: 300, location: "/en5"}, {}}, 1, unreachable},
		"with the search":        {[]reply{{}, {status: 307, location: "https://attacker.example"}}, 2, refused(redirect)},
		"with the search, near":  {[]reply{{}, {status: 307, location: "/api/ajaxSearch"}, {body: mediaFound}}, 2, refused(redirect)},
		"search elsewhere":       {[]reply{page("https://attacker.example/collect")}, 1, refused(endpoint)},
		"search with a password": {[]reply{page("https://user:secret@savetwitter.net/api/ajaxSearch")}, 1, refused(endpoint)},
		"search nowhere":         {[]reply{page("http://[/")}, 1, unreachable},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &provider{replies: tt.replies}
			if status, body := fake.get(t, tweet); status != 503 || body != tt.body || len(fake.asked) != tt.asked {
				t.Errorf("got %d %s after %q, want %d requests and %s", status, body, fake.asked, tt.asked, tt.body)
			}
		})
	}
	fake := &provider{replies: []reply{{status: 302, location: "https://SaveTwitter.net:443/a"}, moved, {status: 302, location: "?b"}, page("https://SAVETWITTER.net"), {body: mediaFound}}}
	if status, body := fake.get(t, tweet); status != 200 || !strings.Contains(body, `"search_url":"https://savetwitter.net/"`) {
		t.Errorf("three allowed redirects gave %d %s after %q", status, body, fake.asked)
	}
}

func TestMediaLinks(t *testing.T) {
	link := func(label, quality, kind, address string) string {
		return fmt.Sprintf(`{"label":%q,"quality":%q,"media_type":%q,"url":%q}`, label, quality, kind, address)
	}
	const file = "https://dl.example/x"
	for name, tt := range map[string]struct{ html, want string }{
		"by its text":        {`<a href="` + file + `">Download&nbsp; <b>Video</b>` + "\n" + ` (HD )</a>`, link("Download Video (HD )", "HD", "video", file)},
		"by its title":       {`<a href="` + file + `" title=" Unduh GIF "> </a>`, link("", "", "video", file)},
		"photo by its text":  {`<a href="` + file + `">PHOTO (1) (2)</a>`, link("PHOTO (1) (2)", "1", "image", file)},
		"photo by its title": {`<a href="` + file + `" title="Image">x</a>`, link("x", "", "image", file)},
		"sound":              {`<a href="` + file + `" title="image">Download Audio</a>`, link("Download Audio", "", "audio", file)},
		"sound file":         {`<a href="https://cdn.example/a.MP3?x=1">()</a>`, link("()", "", "audio", "https://cdn.example/a.MP3?x=1")},
		"by the provider":    {`<a href="https://dl.snapcdn.app/get?token=x">x</a>`, link("x", "", "video", "https://dl.snapcdn.app/get?token=x")},
		"by the video host":  {`<a href="https://video.twimg.com/1">x</a>`, link("x", "", "video", "https://video.twimg.com/1")},
		"by the photo host":  {`<a href="https://pbs.twimg.com/1">x</a>`, link("x", "", "video", "https://pbs.twimg.com/1")},
		"photo files": {`<a href="http://a.example/1.jpg">x</a><a href="http://a.example/2.jpeg?x">x</a><a href="http://a.example/3.png">x</a><a href="http://a.example/4.webp">x</a><a href="http://a.example/5.mp4">x</a>`,
			link("x", "", "image", "http://a.example/1.jpg") + "," + link("x", "", "image", "http://a.example/2.jpeg?x") + "," + link("x", "", "image", "http://a.example/3.png") + "," +
				link("x", "", "image", "http://a.example/4.webp") + "," + link("x", "", "video", "http://a.example/5.mp4")},
		"escaped twice":  {`<a href=" https://a.example/1.mp4?a=1&amp;amp;b=2 ">x</a>`, link("x", "", "video", "https://a.example/1.mp4?a=1&b=2")},
		"the same twice": {`<a href="` + file + `">Download 1</a><a href="` + file + `">Download 2</a>`, link("Download 1", "", "video", file)},
		"others": {`<a>Download</a><a href="/x">Download</a><a href="javascript:download()">Download</a><a href="https://a.example/about">Tentang</a><a href="https://a.example/x.mp4s">x</a>` +
			`<a href="https://a.example/x.jpg/y">x</a><a href="` + file + `">Download</a>`, link("Download", "", "video", file)},
	} {
		t.Run(name, func(t *testing.T) {
			answer, _ := json.Marshal(map[string]any{"status": "ok", "data": tt.html, "msg": "ignored"})
			fake := &provider{replies: []reply{{}, {body: string(answer)}}}
			want := `{"status":"success","data":{"status":"ok","input_url":"` + tweet + `","search_url":"https://savetwitter.net/api/ajaxSearch","media_links":[` + tt.want + `]}}`
			if status, body := fake.get(t, tweet); status != 200 || body != want {
				t.Errorf("got  %d %s\nwant     %s", status, body, want)
			}
		})
	}
}

func TestNoLinks(t *testing.T) {
	for answer, want := range map[string]string{
		`{"status":"ok"}`:                      "No downloadable media links found in result.",
		`{"status":"ok","data":5,"msg":["x"]}`: "No downloadable media links found in result.",
		`{"status":"ok","data":"<p>x</p>"}`:    "No downloadable media links found in result.",
		`{"status":"ok","msg":"Tweet&nbsp;\n<b>not</b> found.<script>x</script>","data":"<p class='error'>y</p>"}`: "Tweet not found.x",
		`{"status":"ok","msg":"a<div>b</div>"}`: "abb",
		`{"status":"ok","data":"<p class='alert x'>Satu  <b>1</b></p><i class='error'> </i><p class='text-danger'>Dua</p><p class='error'>Tiga</p><p class='errors'>x</p>"}`: "Satu 1 | Dua | Tiga",
	} {
		fake := &provider{replies: []reply{{}, {body: answer}}}
		if status, body := fake.get(t, tweet); status != 404 || body != `{"status":"fail","message":"`+want+`"}` {
			t.Errorf("%s gave %d %s, want %s", answer, status, body, want)
		}
	}
}

func TestFailures(t *testing.T) {
	for name, tt := range map[string]struct {
		replies []reply
		asked   int
		status  int
		body    string
	}{
		"challenge":                 {[]reply{{body: "<title>JUST a moment...</title>"}}, 1, 503, blocked},
		"challenge script":          {[]reply{{body: `<script src="/CF-CHL-x">`}}, 1, 503, blocked},
		"challenge for the search":  {[]reply{{}, {body: "<title>Just A Moment...</title>"}}, 2, 503, blocked},
		"page refused":              {[]reply{{status: 403, body: "Just a moment"}}, 1, 503, unreachable},
		"page broken":               {[]reply{{status: 500}}, 1, 503, unreachable},
		"page too large":            {[]reply{{body: strings.Repeat("x", 5<<20+1)}}, 1, 503, unreachable},
		"token too large":           {[]reply{{body: `<input name="cf-turnstile-response" value="` + strings.Repeat("x", 16<<10) + `">`}, {body: mediaFound}}, 1, 503, unreachable},
		"search limited":            {[]reply{{}, {status: 429, body: mediaFound}}, 2, 503, unreachable},
		"search answered with HTML": {[]reply{{}, {body: "<html>secret</html>"}}, 2, 500, internal},
		"search answered nothing":   {[]reply{{}, {}}, 2, 500, internal},
		"search failed":             {[]reply{{}, {body: `{"status":"error","msg":"secret"}`}}, 2, 500, internal},
		"search without a status":   {[]reply{{}, {body: `[]`}}, 2, 500, internal},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &provider{replies: tt.replies}
			if status, body := fake.get(t, tweet); status != tt.status || body != tt.body || len(fake.asked) != tt.asked {
				t.Errorf("got %d %s after %d requests, want %d %s after %d", status, body, len(fake.asked), tt.status, tt.body, tt.asked)
			}
		})
	}
	if status, body := ask(t, server(fakeweb.Web{}), "?url="+tweet); status != 503 || body != unreachable {
		t.Errorf("without a connection got %d %s", status, body)
	}
}

// Clients only see "Internal Server Error"; the owner finds the reason in the log.
func TestReasonInTheLog(t *testing.T) {
	defer slog.SetDefault(slog.Default())
	for answer, reason := range map[string]string{
		"<html>":                            "SaveTwitter response is not valid JSON.",
		`{"status":"error","msg":"secret"}`: "Unexpected status: error",
		`{"data":"secret"}`:                 "Unexpected status: unknown",
	} {
		var log bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
		fake := &provider{replies: []reply{{}, {body: answer}}}
		if status, _ := fake.get(t, tweet); status != 500 || !strings.Contains(log.String(), reason) || strings.Contains(log.String(), "secret") {
			t.Errorf("%s gave %d and logged %s, want %q", answer, status, &log, reason)
		}
	}
}

func TestTimeLimits(t *testing.T) {
	for method, limit := range map[string]time.Duration{"GET": 30 * time.Second, "POST": 45 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			internet := fakeweb.Web{"savetwitter.net": func(_ http.ResponseWriter, r *http.Request) {
				if r.Method == method {
					<-r.Context().Done()
				}
			}}
			started := time.Now()
			if status, body := ask(t, server(internet), "?url="+tweet); status != 503 || body != unreachable || time.Since(started) != limit {
				t.Errorf("%s gave %d %s after %v, want %v", method, status, body, time.Since(started), limit)
			}
		})
	}
}
