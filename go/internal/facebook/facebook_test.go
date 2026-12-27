package facebook

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const (
	reel = "https://www.facebook.com/reel/959282120454830/"
	post = "https://www.facebook.com/story.php?story_fbid=1711555837006452&id=100044561550831"

	restricted = `{"status":"fail","message":"Video ini dibatasi umur atau privat di Facebook, jadi tidak bisa diunduh."}`
	nothing    = `{"status":"fail","message":"Tidak ada video atau foto yang bisa diunduh di postingan ini."}`
	hidden     = `{"status":"fail","message":"Video atau foto tidak ditemukan. Postingan ini mungkin hanya bisa dilihat setelah login."}`
	broken     = `{"status":"error","message":"Facebook video could not be retrieved from either extractor."}`
	busy       = `{"status":"error","message":"Server sedang memproses banyak permintaan. Coba lagi sebentar lagi."}`

	// What yt-dlp says about a video that only a logged-in viewer sees.
	loginOnly = "WARNING: [facebook] impersonation unavailable\nERROR: [facebook] 959282120454830: This video is age-restricted and requires authentication."
	unclear   = "ERROR: [facebook] 1: No video found. Check if this post is accessible in your browser without being logged-in."
)

// facebook stands in for everything a lookup talks to.
type facebook struct {
	pages  map[string]string // HTML by path and query, or "-> address" for a redirect. Others answer 404.
	stdout string            // What yt-dlp prints.
	stderr string            // When set, yt-dlp prints this too and fails.
	helper *reply            // The home helper, if the owner set one up.

	opened []string   // Pages asked for.
	runs   [][]string // Arguments of each yt-dlp run.
	sent   []string   // What the helper was asked.

	lock     sync.Mutex
	measured []string // Files whose size was asked for.
}

// reply is an answer of the home helper. Without a status it is offline.
type reply struct {
	status int
	body   string
}

const (
	helperHost = "100.112.3.60:20129"
	token      = "fixture-token-0123456789-0123456789-0123456"
)

func (f *facebook) internet() fakeweb.Web {
	page := func(w http.ResponseWriter, r *http.Request) {
		f.opened = append(f.opened, r.URL.String())
		if r.Header.Get("User-Agent") != "Mozilla/5.0" || r.Header.Get("Accept") != "text/html,application/xhtml+xml" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		html, found := f.pages[r.URL.RequestURI()]
		if location, moved := strings.CutPrefix(html, "-> "); moved {
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusFound)
		} else if !found {
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = io.WriteString(w, html)
	}
	size := func(w http.ResponseWriter, r *http.Request) {
		f.lock.Lock()
		defer f.lock.Unlock()
		f.measured = append(f.measured, r.Method+" "+r.URL.Path)
		if r.Header.Get("Accept") != "*/*" || r.Header.Get("User-Agent") != "node-fetch/1.0 (+https://github.com/bitinn/node-fetch)" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/moved.mp4":
			w.Header().Set("Location", "/hd.mp4")
			w.WriteHeader(http.StatusFound)
		case "/refused.mp4":
			w.WriteHeader(http.StatusForbidden)
		case "/unknown.mp4":
		case "/huge.mp4":
			w.Header().Set("Content-Length", "9007199254740992")
		default:
			w.Header().Set("Content-Length", "2048")
		}
	}
	internet := fakeweb.Web{"www.facebook.com": page, "facebook.com": page, "video.xx.fbcdn.net": size, "127.0.0.1": size}
	if f.helper != nil && f.helper.status != 0 {
		internet[helperHost] = func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			f.sent = append(f.sent, r.Method+" "+r.URL.Path+" "+r.Header.Get("Content-Type")+" "+string(body))
			w.WriteHeader(f.helper.status)
			_, _ = io.WriteString(w, f.helper.body)
		}
	}
	return internet
}

// server mounts the routes like the app does.
func (f *facebook) server(internet fakeweb.Web, ytdlp string, processes *limiter.Limiter) http.Handler {
	settings := map[string]string{}
	if f.helper != nil {
		settings = map[string]string{"HOME_HELPER_URL": "http://" + helperHost, "HOME_HELPER_TOKEN": token}
	}
	helper := homehelper.New(func(name string) string { return settings[name] })
	helper.HTTP = internet.HTTP()
	client := internet.Client()
	return web.NewServer(web.Group{
		Prefix: "/api/facebook",
		Use:    []web.Middleware{web.ValidateQuery, web.PublicURL(client, "facebook.com", "fb.watch", "fb.gg")},
		Routes: New(client, helper, ytdlp, processes).Routes(),
	})
}

func ask(t *testing.T, handler http.Handler, method, query string) (status int, body string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), method, "/api/facebook"+query, nil))
	return recorder.Code, recorder.Body.String()
}

func (f *facebook) get(t *testing.T, address string) (status int, body string) {
	t.Helper()
	directory := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	exit := 0
	if f.stderr != "" {
		exit = 1
	}
	program := write("yt-dlp", fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" '' >>\"$0.runs\"\ncat \"$0.out\"\ncat \"$0.err\" >&2\nexit %d\n", exit))
	write("yt-dlp.out", f.stdout)
	write("yt-dlp.err", f.stderr)
	runs := write("yt-dlp.runs", "")

	status, body = ask(t, f.server(f.internet(), program, limiter.New(1, 0, time.Second)), "GET", "?url="+url.QueryEscape(address))
	noted, err := os.ReadFile(runs)
	if err != nil {
		t.Fatal(err)
	}
	for run := range strings.SplitSeq(strings.TrimSuffix(string(noted), "\n\n"), "\n\n") {
		if run != "" {
			f.runs = append(f.runs, strings.Split(run, "\n"))
		}
	}
	return status, body
}

// logged returns what the server logs while do runs.
func logged(do func()) string {
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	do()
	return log.String()
}

func TestParameters(t *testing.T) {
	fake := &facebook{}
	server := fake.server(fake.internet(), "/does/not/exist", limiter.New(1, 0, time.Second))
	for _, tt := range []struct {
		method, query string
		status        int
		message       string
	}{
		{"GET", "", 400, "URL is required"},
		{"GET", "?url=", 400, `Parameter \"url\" must be a non-empty string.`},
		{"GET", "?url=https://google.com", 403, "Domain google.com is not allowed."},
		{"GET", "?url=" + url.QueryEscape("<https://www.facebook.com/reel/1/>"), 400, "Invalid URL format"},
		{"HEAD", "", 405, ""},
		{"HEAD", "?url=" + reel, 405, ""},
	} {
		status, body := ask(t, server, tt.method, tt.query)
		want := ""
		if tt.message != "" {
			want = `{"status":"fail","message":"` + tt.message + `"}`
		}
		if status != tt.status || body != want || fake.opened != nil {
			t.Errorf("%s %q gave %d %s after %q, want %d %s", tt.method, tt.query, status, body, fake.opened, tt.status, want)
		}
	}
}

const publicReel = `<meta property="og:image" content="https://scontent.xx.fbcdn.net/t.jpg?a=1&amp;b=2" />
	"browser_native_sd_url":null,"browser_native_sd_url":"https:\/\/VIDEO.xx.fbcdn.net\/v\/sd.mp4?efg=x\u00253D&tag=sd",
	"browser_native_hd_url":"https:\/\/video.xx.fbcdn.net\/v\/hd.mp4?tag=hd","browser_native_hd_url":"https:\/\/video.xx.fbcdn.net\/other.mp4"`

func TestReelFromItsPage(t *testing.T) {
	fake := &facebook{pages: map[string]string{
		"/share/r/abc/": "-> /reel/1327232106279369/?mibextid=x", "/reel/1327232106279369/?mibextid=x": publicReel,
	}}
	status, body := fake.get(t, "https://www.facebook.com/share/r/abc/")
	want := `{"status":"success","data":{"thumbnail":"https://scontent.xx.fbcdn.net/t.jpg?a=1&b=2","videos":[` +
		`{"quality":"hd","url":"https://video.xx.fbcdn.net/v/hd.mp4?tag=hd","size":2048,"fSize":"2.0 KB"},` +
		`{"quality":"sd","url":"https://video.xx.fbcdn.net/v/sd.mp4?efg=x%3D&tag=sd","size":2048,"fSize":"2.0 KB"}],"images":[],"photoCount":0}}`
	if status != 200 || body != want {
		t.Errorf("got  %d %s\nwant     %s", status, body, want)
	}
	if len(fake.opened) != 2 || fake.runs != nil {
		t.Errorf("opened %q and started %q", fake.opened, fake.runs)
	}
}

func TestReelPageLinks(t *testing.T) {
	const video = `{"status":"success","data":{"thumbnail":"","videos":[{"quality":"%s","url":"https://video.xx.fbcdn.net/a.mp4","size":2048,"fSize":"2.0 KB"}],"images":[],"photoCount":0}}`
	const good = `"browser_native_%s_url":"https:\/\/video.xx.fbcdn.net\/a.mp4"`
	for name, tt := range map[string]struct{ page, want string }{
		"only sd":          {fmt.Sprintf(good, "sd"), fmt.Sprintf(video, "sd")},
		"twice the same":   {fmt.Sprintf(good, "hd") + fmt.Sprintf(good, "sd"), fmt.Sprintf(video, "hd")},
		"a malformed link": {`"browser_native_hd_url":"https:\/\/video.xx.fbcdn.net\/\x"` + fmt.Sprintf(good, "sd"), fmt.Sprintf(video, "sd")},
		"another host":     {`"browser_native_hd_url":"https:\/\/evil.example.com\/a.mp4"`, ""},
		"a similar host":   {`"browser_native_hd_url":"https:\/\/fbcdn.net.evil.com\/a.mp4","browser_native_sd_url":"https:\/\/evilfbcdn.net\/a.mp4"`, ""},
		"no https":         {`"browser_native_hd_url":"http:\/\/video.xx.fbcdn.net\/a.mp4"`, ""},
		"no link":          {`"browser_native_hd_url":null`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &facebook{pages: map[string]string{"/reel/959282120454830/": tt.page}, stdout: "{}"}
			status, body := fake.get(t, reel)
			if tt.want == "" {
				if status != 404 || body != nothing || len(fake.runs) != 1 {
					t.Errorf("got %d %s after %q; want yt-dlp to be asked", status, body, fake.runs)
				}
			} else if status != 200 || body != tt.want || fake.runs != nil {
				t.Errorf("got %d %s after %q, want %s", status, body, fake.runs, tt.want)
			}
		})
	}
}

func TestFallsBackToYtDlp(t *testing.T) {
	fake := &facebook{pages: map[string]string{"/watch?v=123": "<html></html>"}, stdout: `{"id":"123","thumbnail":"https://video.xx.fbcdn.net/thumb.jpg","formats":[
		{"format_id":"sd","ext":"mp4","url":"https://video.xx.fbcdn.net/sd.mp4","filesize":1024,"height":null,"vcodec":null,"acodec":null},
		{"format_id":"HD","ext":"mp4","url":"https://video.xx.fbcdn.net/hd.mp4","filesize":2048},
		{"format_id":"again","ext":"mp4","url":"https://video.xx.fbcdn.net/hd.mp4"},
		{"format_id":"1","ext":"mp4","url":"https://video.xx.fbcdn.net/tall.mp4","height":720,"filesize":null},
		{"format_id":"2","ext":"mp4","url":"https://video.xx.fbcdn.net/small.mp4","height":719,"filesize":-5},
		{"format_id":"dash","ext":"mp4","url":"https://video.xx.fbcdn.net/silent.mp4","acodec":"none"},
		{"format_id":"dash","ext":"mp4","url":"https://video.xx.fbcdn.net/dark.mp4","vcodec":"none"},
		{"format_id":"audio","ext":"m4a","url":"https://video.xx.fbcdn.net/audio.m4a"},
		{"format_id":"file","ext":"mp4","url":"file:///etc/passwd"},
		{"format_id":"private","ext":"mp4","url":"http://100.64.0.1/private.mp4"},
		{"format_id":"plain","ext":"mp4","url":"http://video.xx.fbcdn.net/plain.mp4"},
		{"format_id":"other","ext":"mp4","url":"https://fbcdn.net.evil.test/other.mp4"},
		{"format_id":"none","ext":"mp4"},null]}`}
	status, body := fake.get(t, "https://www.facebook.com/watch?v=123")
	want := `{"status":"success","data":{"thumbnail":"https://video.xx.fbcdn.net/thumb.jpg","videos":[` +
		`{"quality":"sd","url":"https://video.xx.fbcdn.net/sd.mp4","size":1024,"fSize":"1.0 KB"},` +
		`{"quality":"hd","url":"https://video.xx.fbcdn.net/hd.mp4","size":2048,"fSize":"2.0 KB"},` +
		`{"quality":"hd","url":"https://video.xx.fbcdn.net/tall.mp4","size":2048,"fSize":"2.0 KB"},` +
		`{"quality":"sd","url":"https://video.xx.fbcdn.net/small.mp4","size":2048,"fSize":"2.0 KB"}],"images":[],"photoCount":0}}`
	if status != 200 || body != want {
		t.Errorf("got  %d %s\nwant     %s", status, body, want)
	}
	if want := [][]string{{
		"--ignore-config", "--use-extractors", "facebook.*", "--no-playlist", "--skip-download", "--socket-timeout", "15", "--retries", "1",
		"--dump-single-json", "--", "https://www.facebook.com/watch/?v=123",
	}}; !slices.EqualFunc(fake.runs, want, slices.Equal) {
		t.Errorf("yt-dlp got %q, want %q", fake.runs, want)
	}
	slices.Sort(fake.measured)
	if want := []string{"HEAD /small.mp4", "HEAD /tall.mp4"}; !slices.Equal(fake.measured, want) {
		t.Errorf("asked for the size with %q, want %q", fake.measured, want)
	}
}

func TestUnknownSizes(t *testing.T) {
	fake := &facebook{stdout: `{"formats":[
		{"ext":"mp4","url":"https://video.xx.fbcdn.net/moved.mp4"},{"ext":"mp4","url":"https://video.xx.fbcdn.net/refused.mp4"},
		{"ext":"mp4","url":"https://video.xx.fbcdn.net/unknown.mp4"},{"ext":"mp4","url":"https://video.xx.fbcdn.net/huge.mp4"},
		{"ext":"mp4","url":"https://offline.xx.fbcdn.net/a.mp4"}]}`}
	status, body := fake.get(t, reel)
	if status != 200 || strings.Count(body, `"size":0,"fSize":"0 B"`) != 5 || len(fake.measured) != 4 {
		t.Errorf("got %d %s after %q", status, body, fake.measured)
	}
}

// yt-dlp gets the number of a video and nothing else of a link. A redirect can
// lose the number of a removed or restricted reel.
func TestTheAddressGivenToYtDlp(t *testing.T) {
	pages := map[string]string{
		"/reel/1/": "-> /", "/": "home", "/watch/?v=5": "-> /somewhere/", "/somewhere/": "x", "/someone/videos/7/": "-> /",
		"/share/v/abc/": "-> /watch/live/?ref=watch&v=9", "/watch/live/?ref=watch&v=9": "x",
	}
	for given, want := range map[string]string{
		"https://www.facebook.com/reel/1/":                      "1",
		"https://WWW.Facebook.com/reel/1/?mibextid=2":           "1",
		"https://www.facebook.com/watch/?v=5":                   "5",
		"https://m.facebook.com/video.php?ref=8&v=6":            "6",
		"https://www.facebook.com/someone/videos/7/":            "7",
		"https://www.facebook.com/someone/videos/a-title/8/":    "8",
		"https://www.facebook.com/someone/videos/vb.123/8?t=1":  "8",
		"https://www.facebook.com/share/v/abc/":                 "9",
		"https://l.facebook.com/l.php/videos/3?u=http://evil/":  "3",
		"https://l.facebook.com/l.php?u=http://evil/&v=4#!/x/1": "4",
		"https://www.facebook.com/l.php?u=x#!/x/videos/2":       "2",
	} {
		fake := &facebook{pages: pages, stdout: "{}"}
		if status, body := fake.get(t, given); status != 404 || len(fake.runs) != 1 {
			t.Errorf("%s gave %d %s after %q", given, status, body, fake.runs)
			continue
		}
		if got, want := fake.runs[0][len(fake.runs[0])-1], "https://www.facebook.com/watch/?v="+want; got != want {
			t.Errorf("%s was looked up as %q, want %q", given, got, want)
		}
	}
}

// yt-dlp would follow these to any other site, or finds nothing there.
func TestLooksUpNothingButVideos(t *testing.T) {
	pages := map[string]string{"/": "home", "/share/v/abc/": "-> /someone/other/9/?a=b", "/someone/other/9/?a=b": "x", "/share/v/login/": "-> /login/?next=", "/login/?next=": "x"}
	for _, link := range []string{
		"https://l.facebook.com/l.php?u=http%3A%2F%2F127.0.0.1%2F", "https://www.facebook.com/l.php?u=http%3A%2F%2F127.0.0.1%2F#!/x/videos/a",
		"https://www.facebook.com/flx/warn/?u=http%3A%2F%2F127.0.0.1%2Fvideos%2F1", "https://www.facebook.com/plugins/video.php?href=http%3A%2F%2F127.0.0.1%2Fvideos%2F1",
		"https://fb.watch/xyz/", " https://WWW.Facebook.com:443 ", "https://www.facebook.com/unknown", "https://www.facebook.com/share/v/abc/", "https://www.facebook.com/share/v/login/",
	} {
		fake := &facebook{pages: pages, stdout: `{"formats":[{"ext":"mp4","url":"https://video.xx.fbcdn.net/a.mp4"}]}`, helper: &reply{200, foundAtHome}}
		if status, body := fake.get(t, link); status != 503 || body != broken || fake.runs != nil || fake.sent != nil {
			t.Errorf("%s gave %d %s after %q and %q", link, status, body, fake.runs, fake.sent)
		}
	}
}

func TestEmptyPageIsOpenedOnce(t *testing.T) {
	fake := &facebook{pages: map[string]string{"/reel/1/": ""}, stdout: "{}"}
	if status, body := fake.get(t, " https://WWW.Facebook.com/reel/1/"); status != 404 || body != nothing || len(fake.opened) != 1 {
		t.Errorf("got %d %s after %q", status, body, fake.opened)
	}
}

func TestFailuresOfYtDlp(t *testing.T) {
	for name, tt := range map[string]struct {
		stdout, stderr string
		status         int
		body           string
	}{
		"age-restricted":    {"", "ERROR: This video is age-restricted", 403, restricted},
		"for an account":    {"", "ERROR: This video requires authentication", 403, restricted},
		"for a member":      {"", "ERROR: You must log in to continue", 403, restricted},
		"login required":    {"", "ERROR: Login Required", 403, restricted},
		"not public":        {"", "ERROR: This video is only available for registered users", 403, restricted},
		"no video":          {"", unclear, 404, hidden},
		"no formats":        {"", "ERROR: [facebook] 1: No video formats found!; please report this issue", 404, hidden},
		"another failure":   {"", "ERROR: [facebook] Cannot parse data", 503, broken},
		"not JSON":          {"<html>", "", 503, broken},
		"nothing printed":   {"", "", 503, broken},
		"nothing found":     {`{"formats":"x"}`, "", 404, nothing},
		"null":              {"null", "", 404, nothing},
		"only silent video": {`{"formats":[{"ext":"mp4","url":"https://video.xx.fbcdn.net/silent.mp4","acodec":"none"}]}`, "", 404, nothing},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &facebook{stdout: tt.stdout, stderr: tt.stderr}
			log := logged(func() {
				if status, body := fake.get(t, reel); status != tt.status || body != tt.body {
					t.Errorf("got %d %s, want %d %s", status, body, tt.status, tt.body)
				}
			})
			// Without a helper there is nothing to warn about.
			if strings.Contains(log, "home lookup") || strings.Contains(log, "yt-dlp fallback failed") != (tt.body == broken) {
				t.Errorf("logged %s", log)
			}
		})
	}
	fake := &facebook{}
	log := logged(func() {
		handler := fake.server(fake.internet(), "/does/not/exist", limiter.New(1, 0, time.Second))
		if status, body := ask(t, handler, "GET", "?url="+reel); status != 503 || body != broken {
			t.Errorf("a missing yt-dlp gave %d %s", status, body)
		}
	})
	if !strings.Contains(log, "/does/not/exist: no such file or directory") {
		t.Errorf("logged %s", log)
	}
}

func TestBusyServer(t *testing.T) {
	processes := limiter.New(1, 0, time.Second)
	_ = processes.Do(t.Context(), func() error {
		fake := &facebook{}
		if status, body := ask(t, fake.server(fake.internet(), "/does/not/exist", processes), "GET", "?url="+reel); status != 503 || body != busy {
			t.Errorf("got %d %s, want %s", status, body, busy)
		}
		return nil
	})
}

const (
	foundAtHome = `{"thumbnail":"https://video.xx.fbcdn.net/t.jpg","formats":[
		{"format_id":"hd","ext":"mp4","url":"https://video.xx.fbcdn.net/hd.mp4","height":null,"vcodec":null,"acodec":null,"filesize":4096},
		{"format_id":"1v","ext":"mp4","url":"https://video.xx.fbcdn.net/silent.mp4","height":1280,"vcodec":"av01","acodec":"none","filesize":1}]}`
	homeVideo = `{"status":"success","data":{"thumbnail":"https://video.xx.fbcdn.net/t.jpg","videos":[` +
		`{"quality":"hd","url":"https://video.xx.fbcdn.net/hd.mp4","size":4096,"fSize":"4.0 KB"}],"images":[],"photoCount":0}}`
)

func TestAsksTheHelperForWhatOnlyAMemberSees(t *testing.T) {
	for _, stderr := range []string{loginOnly, unclear, "ERROR: [facebook] 1: No video formats found!; please report this issue"} {
		fake := &facebook{stderr: stderr, helper: &reply{200, foundAtHome}}
		status, body := fake.get(t, "HTTP://m.facebook.com/reel/1/?a=b&c=d")
		if status != 200 || body != homeVideo {
			t.Errorf("%q gave %d %s, want %s", stderr, status, body, homeVideo)
		}
		if want := []string{`POST /facebook application/json {"url":"https://www.facebook.com/watch/?v=1"}`}; !slices.Equal(fake.sent, want) {
			t.Errorf("the helper got %q, want %q", fake.sent, want)
		}
	}
	// The account is not used for a failure unrelated to login.
	fake := &facebook{stderr: "ERROR: [facebook] Cannot parse data", helper: &reply{200, foundAtHome}}
	if status, body := fake.get(t, reel); status != 503 || body != broken || fake.sent != nil {
		t.Errorf("got %d %s after asking %q", status, body, fake.sent)
	}
}

func TestAnswersOfTheHelper(t *testing.T) {
	const failed = `msg="Facebook home lookup failed" `
	detail := func(text string) *reply {
		return &reply{422, fmt.Sprintf(`{"error":"lookup_failed","detail":%q}`, text)}
	}
	for name, tt := range map[string]struct {
		stderr string
		helper *reply
		status int
		body   string
		log    string
	}{
		"lookup failed":      {loginOnly, detail("ERROR: Cannot parse data"), 403, restricted, failed + `status=422 error=lookup_failed detail="ERROR: Cannot parse data"`},
		"offline":            {loginOnly, &reply{}, 403, restricted, failed + "error=request_failed"},
		"broken":             {loginOnly, &reply{500, "{}"}, 403, restricted, failed + "error=request_failed"},
		"garbage":            {loginOnly, &reply{200, "<html>"}, 403, restricted, failed + "error=request_failed"},
		"garbage while busy": {unclear, &reply{429, "<html>"}, 404, hidden, failed + "error=request_failed"},
		"busy":               {loginOnly, &reply{429, `{"error":"busy"}`}, 503, busy, ""},
		// A logged-in viewer sees that there is no video, unless the login has expired.
		"no formats":    {loginOnly, detail("ERROR: [facebook] 1: No video formats found!; please report this issue"), 404, nothing, ""},
		"no video":      {unclear, detail("No video found in this post"), 404, nothing, ""},
		"login expired": {unclear, detail(unclear), 404, hidden, failed + `status=422 error=lookup_failed detail="` + unclear + `"`},
		"silent video":  {loginOnly, &reply{200, `{"formats":[{"ext":"mp4","url":"https://video.xx.fbcdn.net/silent.mp4","acodec":"none"}]}`}, 404, nothing, ""},
		"null":          {loginOnly, &reply{200, "null"}, 404, nothing, ""},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &facebook{stderr: tt.stderr, helper: tt.helper}
			log := logged(func() {
				if status, body := fake.get(t, reel); status != tt.status || body != tt.body {
					t.Errorf("got %d %s, want %d %s", status, body, tt.status, tt.body)
				}
			})
			if !strings.Contains(log, tt.log) || (tt.log == "" && strings.Contains(log, failed)) || strings.Contains(log, token) || strings.Contains(log, helperHost) {
				t.Errorf("logged %s\nwant %s", log, tt.log)
			}
		})
	}
}

// Heroku cuts a request off after 30 seconds.
func TestGivesUpEarlyEnough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		silent := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
		fake := &facebook{helper: &reply{200, "{}"}}
		internet := fake.internet()
		internet["www.facebook.com"], internet[helperHost] = silent, silent
		started := time.Now()
		handler := fake.server(internet, "/does/not/exist", limiter.New(1, 0, time.Second))
		if status, body := ask(t, handler, "GET", "?url="+url.QueryEscape(post)); status != 404 || body != hidden {
			t.Errorf("got %d %s, want %s", status, body, hidden)
		}
		if waited := time.Since(started); waited != 30*time.Second {
			t.Errorf("answered after %v, want 8 s for the page and 22 s for the helper", waited)
		}
	})
}
