package avscan

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/proc"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const noResults = `echo '{"status":"ok","results":[]}'`

var picture = bytes.Repeat([]byte("picture "), 10)

// installation is a server whose Python is a shell script. Temporary files and
// the traces of that script end up in folder.
type installation struct {
	*Service
	folder string
}

func install(t *testing.T, internet fakeweb.Web, python string) installation {
	folder := t.TempDir()
	t.Setenv("TMPDIR", folder)
	program, script := filepath.Join(folder, "python"), filepath.Join(folder, "avscan_scraper.py")
	if err := errors.Join(
		os.WriteFile(program, []byte("#!/bin/sh\ncd "+folder+"\necho run >> runs\n"+python), 0o755),
		os.WriteFile(script, nil, 0o600),
	); err != nil {
		t.Fatal(err)
	}
	return installation{New(internet.Client(), program, script, limiter.New(1, 0, time.Second)), folder}
}

func (i installation) send(method, target, contentType string, body []byte) *httptest.ResponseRecorder {
	server := web.NewServer(web.Group{Prefix: "/api/avscan", Use: []web.Middleware{web.JSONBody, web.ImageBody(maxImage)}, Routes: i.Routes()})
	request := httptest.NewRequest(method, "/api/avscan"+target, bytes.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	return recorder
}

// runs counts how often Python was started.
func (i installation) runs() int {
	runs, _ := os.ReadFile(filepath.Join(i.folder, "runs"))
	return strings.Count(string(runs), "run")
}

func (i installation) checkNoLeftovers(t *testing.T) {
	t.Helper()
	if left, _ := filepath.Glob(filepath.Join(i.folder, "avscan-*")); left != nil {
		t.Errorf("temporary files stayed behind: %v", left)
	}
}

func expect(t *testing.T, answer *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if answer.Code != status || strings.TrimSpace(answer.Body.String()) != body {
		t.Errorf("got %d %s\nwant %d %s", answer.Code, answer.Body, status, body)
	}
}

func TestSearchByUpload(t *testing.T) {
	t.Setenv("BOT_API_KEY", "secret")
	i := install(t, nil, `
[ $# = 2 ] && [ "$1" = "$PWD/avscan_scraper.py" ] && [ -z "$BOT_API_KEY" ] || exit 9
cp "$2" received
echo '{"status": "ok", "results": [{"video_code": "ABC-1", "best_similarity": 100.0, "best_timestamp": "00:01:02", "best_thumb": "https://a/<b>&c",
  "frames": [{"image_name": "x_00-01-02.jpg", "similarity": 1e-05, "timestamp": "Cover", "thumb_url": ""}, {"image_name": 7}],
  "watch_urls": {"missav": "m", "javdb": "d", "javbus": "b", "avscan_direct": "a"}}, {"video_code": "猫", "frames": []}]}'`)

	expect(t, i.send("POST", "?url=http://ignored.example/", "image/png", picture), 200, `{"status":"success","data":[`+
		`{"video_code":"ABC-1","best_similarity":100,"best_timestamp":"00:01:02","best_thumb":"https://a/<b>&c",`+
		`"frames":[{"image_name":"x_00-01-02.jpg","similarity":0.00001,"timestamp":"Cover","thumb_url":""},{"image_name":7,"similarity":0,"timestamp":"","thumb_url":""}],`+
		`"watch_urls":{"missav":"m","javdb":"d","javbus":"b","avscan_direct":"a"}},`+
		`{"video_code":"猫","best_similarity":0,"best_timestamp":"","best_thumb":"","frames":[],"watch_urls":{"missav":"","javdb":"","javbus":"","avscan_direct":""}}]}`)
	if received, _ := os.ReadFile(filepath.Join(i.folder, "received")); !bytes.Equal(received, picture) {
		t.Errorf("Python received %q", received)
	}
	i.checkNoLeftovers(t)
}

func TestSearchByURL(t *testing.T) {
	var headers []string
	internet := fakeweb.Web{"a.example": func(w http.ResponseWriter, r *http.Request) {
		headers = append(headers, r.UserAgent()+" "+r.Header.Get("Accept"))
		if r.URL.Path == "/moved" {
			w.Header().Set("Location", "x/../p.png?size=1")
			w.WriteHeader(307)
			return
		}
		if r.URL.RequestURI() != "/p.png?size=1" {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write(picture)
	}}
	i := install(t, internet, `cp "$2" received; `+noResults)
	for _, request := range []struct{ method, target, contentType, body string }{
		{"GET", "?url=+http://a.example/moved+", "", ""},
		{"POST", "?url=http://a.example/p.png?size=1", "application/json", `{"url":"http://b.example/"}`},
		{"POST", "?url=http://a.example/p.png?size=1", "image/png", ""},
		{"POST", "", "application/json", `{"url":" http://a.example/p.png?size=1\n"}`},
	} {
		_ = os.Remove(filepath.Join(i.folder, "received"))
		expect(t, i.send(request.method, request.target, request.contentType, []byte(request.body)), 200, `{"status":"success","data":[]}`)
		if received, _ := os.ReadFile(filepath.Join(i.folder, "received")); !bytes.Equal(received, picture) {
			t.Errorf("%v: Python received %q", request, received)
		}
	}
	for _, sent := range headers {
		if sent != "Hararest/1.0 image/png,image/jpeg,image/webp" {
			t.Errorf("unexpected headers %q", sent)
		}
	}
	i.checkNoLeftovers(t)
}

func TestRefusesBeforePythonStarts(t *testing.T) {
	requests := 0
	internet := fakeweb.Web{"a.example": func(w http.ResponseWriter, r *http.Request) {
		requests++
		switch path := r.URL.Path; path {
		case "/404":
			w.WriteHeader(404)
		case "/nowhere":
			w.WriteHeader(302)
		case "/private", "/loop":
			w.Header().Set("Location", map[string]string{"/private": "http://127.0.0.1/", "/loop": "/loop"}[path])
			w.WriteHeader(302)
		case "/tiny":
			_, _ = w.Write(picture[:49])
		case "/huge":
			_, _ = w.Write(make([]byte, maxImage+1))
		}
	}}
	i := install(t, internet, noResults)
	for _, test := range []struct {
		target, contentType, body string
		requests, status          int
		message                   string
	}{
		{"", "", "", 0, 400, "Image file or image URL is required"},
		{"?url=+", "", "", 0, 400, "Image file or image URL is required"},
		{"", "image/png", "", 0, 400, "Image file or image URL is required"},
		{"", "text/plain", "http://a.example/tiny", 0, 400, "Image file or image URL is required"},
		{"", "application/json", `{"url":5}`, 0, 400, "Image file or image URL is required"},
		{"", "application/json", `{"URL":"http://a.example/tiny"}`, 0, 400, "Image file or image URL is required"},
		{"", "application/json", `["http://a.example/tiny"]`, 0, 400, "Image file or image URL is required"},
		{"", "image/png", string(picture[:49]), 0, 400, "Image buffer is too small or invalid"},
		{"?url=ftp://a.example/", "", "", 0, 400, "Invalid URL protocol. Only HTTP and HTTPS are allowed."},
		{"?url=http://127.0.0.1/", "", "", 0, 403, "Target URL resolves to a private or restricted IP address."},
		{"?url=http://a.example/private", "", "", 1, 403, "Target URL resolves to a private or restricted IP address."},
		{"?url=http://a.example/nowhere", "", "", 1, 503, "Image URL redirect has no location"},
		{"?url=http://a.example/loop", "", "", 4, 400, "Too many image URL redirects"},
		{"?url=http://a.example/404", "", "", 1, 400, "Failed to download image from URL"},
		{"?url=http://a.example/huge", "", "", 1, 400, "Failed to download image from URL"},
		{"?url=http://offline.example/", "", "", 0, 400, "Failed to download image from URL"},
		{"?url=http://a.example/tiny", "", "", 1, 400, "Image buffer is too small or invalid"},
	} {
		requests = 0
		answer := i.send("POST", test.target, test.contentType, []byte(test.body))
		if answer.Code != test.status || !strings.Contains(answer.Body.String(), `"message":"`+test.message+`"`) || requests != test.requests {
			t.Errorf("%s %s: got %d %s after %d requests", test.target, test.body, answer.Code, answer.Body, requests)
		}
	}
	if i.runs() != 0 {
		t.Error("Python was started")
	}
}

func TestScriptIsMissing(t *testing.T) {
	i := install(t, nil, noResults)
	_ = os.Remove(i.script)
	expect(t, i.send("GET", "?url=http://a.example/", "", nil), 500, `{"status":"error","message":"Internal Server Error"}`)
}

func TestFailuresKeepTheirDetailsPrivate(t *testing.T) {
	const unavailable = "AVScan sedang tidak tersedia. Coba lagi nanti."
	for _, test := range []struct {
		python          string
		status          int
		message, reason string
	}{
		{`echo '{"status":"error","message":"AVScan rate limit exceeded. Timed out."}' >&2; exit 1`, 429, "AVScan sedang membatasi permintaan. Coba lagi nanti.", "rate_limited"},
		{`echo 'RATE LIMIT' >&2; exit 1`, 429, "AVScan sedang membatasi permintaan. Coba lagi nanti.", "rate_limited"},
		{`echo '{"message":"Read timed out. (/tmp/x)"}' >&2; exit 1`, 503, "AVScan tidak merespons tepat waktu. Coba lagi nanti.", "timeout"},
		{`echo '{"message":"Image data is too small or corrupt."}' >&2; exit 1`, 400, "Gambar tidak valid atau rusak.", "invalid_image"},
		{`echo '{"message":"Invalid image: blocked by cloudflare"}' >&2; exit 1`, 400, "Gambar tidak valid atau rusak.", "invalid_image"},
		{`echo '{"message":"AVScan request was blocked by Cloudflare."}' >&2; exit 1`, 503, "AVScan menolak akses sementara. Coba lagi nanti.", "blocked"},
		{`echo '{"message":"Image file not found: /tmp/avscan-1.img"}' >&2; exit 1`, 503, unavailable, "scraper_failed"},
		{`echo '{"message":5}' >&2; exit 1`, 503, unavailable, "scraper_failed"},
		{`echo 'Traceback (most recent call last): File "/app/x.py"' >&2; exit 1`, 503, unavailable, "scraper_failed"},
		{`echo 'rate limit' >&2; echo 'not json'`, 503, unavailable, "scraper_failed"},
		{`exit 3`, 503, unavailable, "scraper_failed"},
		{`echo '{"results":[{"best_similarity":NaN}]}'`, 503, unavailable, "scraper_failed"},
		{`head -c 11000000 /dev/zero`, 503, unavailable, "scraper_failed"},
	} {
		var log bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
		i := install(t, nil, test.python)
		expect(t, i.send("POST", "", "image/png", picture), test.status, fmt.Sprintf(`{"status":%q,"message":%q}`, map[bool]string{true: "error", false: "fail"}[test.status >= 500], test.message))
		if !strings.Contains(log.String(), `msg="AVScan scraper failed" reason=`+test.reason) {
			t.Errorf("%s: logged %s", test.python, log.String())
		}
		i.checkNoLeftovers(t)
	}
	slog.SetDefault(slog.New(slog.DiscardHandler))
}

func TestPythonThatHangsIsATimeout(t *testing.T) {
	err := publicError(&proc.Error{Err: errors.New("deadline"), TimedOut: true})
	if apperr.Status(err) != 504 || err.Error() != "AVScan tidak merespons tepat waktu. Coba lagi nanti." {
		t.Errorf("got %d %v", apperr.Status(err), err)
	}
}

func TestSharesTheProcessLimit(t *testing.T) {
	i := install(t, nil, noResults)
	_ = i.processes.Do(t.Context(), func() error {
		expect(t, i.send("POST", "", "image/png", picture), 503, `{"status":"error","message":"`+limiter.ErrBusy.Error()+`"}`)
		return nil
	})
	if i.runs() != 0 {
		t.Error("Python was started")
	}
	i.checkNoLeftovers(t)
}
