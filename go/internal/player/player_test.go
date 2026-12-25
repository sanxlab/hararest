package player

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/jobs"
	"github.com/sanxlab/hararest/go/internal/web"
	"github.com/sanxlab/hararest/go/internal/youtube"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const (
	songA   = "https://www.youtube.com/watch?v=jNQXAC9IVRw"
	songB   = "https://www.youtube.com/watch?v=BaW_jenozKc"
	address = "https://api.example.com"
)

var (
	audioA = bytes.Repeat([]byte{'A'}, 150_001)
	audioB = bytes.Repeat([]byte{'B'}, 81_000)
)

// fakeYouTube knows two songs.
type fakeYouTube struct {
	directory string
	results   []youtube.SearchResult
	info      *youtube.VideoInfo                      // Instead of what it knows.
	failure   error                                   // Of the download.
	written   func(ctx context.Context, audio string) // Runs when a download is complete.
	lock      sync.Mutex
	asked     []string
}

func newYouTube(t *testing.T) *fakeYouTube {
	return &fakeYouTube{directory: t.TempDir(), results: []youtube.SearchResult{{ID: "jNQXAC9IVRw"}}}
}

func (f *fakeYouTube) note(question string) {
	f.lock.Lock()
	defer f.lock.Unlock()
	f.asked = append(f.asked, question)
}

func (f *fakeYouTube) Search(_ context.Context, query string, limit int) ([]youtube.SearchResult, error) {
	f.note("search " + query)
	return f.results[:min(limit, len(f.results))], nil
}

func (f *fakeYouTube) Info(_ context.Context, url string) (*youtube.VideoInfo, error) {
	f.note("info " + url)
	if f.info != nil {
		return f.info, nil
	}
	return video(map[string]string{songA: "Song A", songB: "Song B"}[url], "Artist", 19), nil
}

func video(title, artist string, seconds float64) *youtube.VideoInfo {
	return &youtube.VideoInfo{Title: title, Duration: youtube.Optional[float64]{Value: seconds}, Channel: youtube.ChannelInfo{Name: youtube.Optional[string]{Value: artist}}}
}

func (f *fakeYouTube) DownloadAudio(ctx context.Context, url string, options youtube.Download) (string, error) {
	f.note("audio " + url)
	if f.failure != nil {
		return "", f.failure
	}
	if options.MaxBytes != 24<<20 || options.Directory != "" {
		return "", errors.New("unexpected download options")
	}
	file, err := os.CreateTemp(f.directory, "*.mp3")
	if err != nil {
		return "", err
	}
	defer file.Close()
	if _, err := file.Write(map[string][]byte{songA: audioA, songB: audioB}[url]); err != nil {
		return "", err
	}
	if f.written != nil {
		f.written(ctx, file.Name())
	}
	return file.Name(), nil
}

// leftovers are the downloads nobody removed.
func (f *fakeYouTube) leftovers(t *testing.T) []string {
	files, err := filepath.Glob(filepath.Join(f.directory, "*"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func newService(songs YouTube, publicURL string) *Service {
	service := New(songs, publicURL)
	service.guard.Lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("142.250.4.91")}, nil
	}
	return service
}

// newSite answers like the real server, without its checks for clients.
func newSite(service *Service, queue *jobs.Service) http.Handler {
	api := web.Group{Prefix: "/api/player", Use: []web.Middleware{web.JSONBody}, Routes: service.Routes()}
	if queue != nil {
		api.Routes = append(api.Routes, web.Route{Method: "POST", Path: "/jobs", Handler: service.CreateJob(queue)})
	}
	return web.NewServer(api, web.Group{Prefix: "/player", Routes: service.Pages()})
}

func send(handler http.Handler, method, target, body string, headers ...string) *httptest.ResponseRecorder {
	return sendWith(context.Background(), handler, method, target, body, headers...)
}

func sendWith(ctx context.Context, handler http.Handler, method, target, body string, headers ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i < len(headers); i += 2 {
		request.Header.Add(headers[i], headers[i+1])
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// play asks for a song and returns what the listener needs.
func play(t *testing.T, site http.Handler, query string) card {
	t.Helper()
	response := send(site, "POST", "/api/player/sessions", `{"query":`+quote(query)+`}`)
	var answer struct{ Data card }
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != 201 {
		t.Fatalf("no session for %q: %d %s", query, response.Code, response.Body)
	}
	return answer.Data
}

func quote(text string) string {
	quoted, _ := json.Marshal(text)
	return string(quoted)
}

func message(response *httptest.ResponseRecorder) string {
	var failure web.Failure
	_ = json.Unmarshal(response.Body.Bytes(), &failure)
	return failure.Message
}

func TestSessions(t *testing.T) {
	songs := newYouTube(t)
	service := newService(songs, address)
	defer service.Close()
	site := newSite(service, nil)
	before := time.Now()
	response := send(site, "POST", "/api/player/sessions", `{"query":" song title "}`)
	if response.Code != 201 || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("answer = %d %v %s", response.Code, response.Header(), response.Body)
	}
	var answer struct {
		Status string
		Data   card
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	a := answer.Data
	expires, err := time.Parse(time.RFC3339, a.ExpiresAt)
	if err != nil || expires.Before(before.Add(30*time.Minute-time.Second)) || expires.After(time.Now().Add(30*time.Minute)) {
		t.Errorf("expiresAt = %s, %v", a.ExpiresAt, err)
	}
	want := `{"status":"success","data":{"id":"` + a.ID + `","title":"Song A","artist":"Artist","duration":19,"size":150001,` +
		`"mimeType":"audio/mpeg","expiresAt":"` + a.ExpiresAt + `","wsUrl":"wss://api.example.com/ws/player/` + a.ID +
		`","playerUrl":"https://api.example.com/player/` + a.ID + `","html":`
	if len(a.ID) != 48 || answer.Status != "success" || !strings.HasPrefix(response.Body.String(), want) {
		t.Errorf("answer = %.600s", response.Body)
	}
	if b := play(t, site, songB); b.ID == a.ID || b.Title != "Song B" || b.Size != len(audioB) {
		t.Errorf("second session = %+v", b.track)
	}
	if want := []string{"search song title", "info " + songA, "audio " + songA, "info " + songB, "audio " + songB}; !slices.Equal(songs.asked, want) {
		t.Errorf("asked %q, want %q", songs.asked, want)
	}
	if files := songs.leftovers(t); len(files) > 0 {
		t.Errorf("downloads left behind: %v", files)
	}
}

func TestInvalidQueries(t *testing.T) {
	songs := newYouTube(t)
	site := newSite(newService(songs, address), nil)
	for _, body := range []string{
		``, `{}`, `[]`, `{"query":null}`, `{"query":""}`, `{"query":"  "}`, `{"query":[]}`, `{"query":{"query":"test"}}`, `{"query":5}`,
		`{"Query":"song"}`, `{"query":"` + strings.Repeat("x", 501) + `"}`, `{"query":"` + strings.Repeat("🎵", 251) + `"}`,
	} {
		response := send(site, "POST", "/api/player/sessions", body)
		if response.Code != 400 || message(response) != "Query must be a non-empty string of at most 500 characters." {
			t.Errorf("%.40s gave %d %s", body, response.Code, response.Body)
		}
	}
	if len(songs.asked) > 0 {
		t.Errorf("YouTube was asked %q", songs.asked)
	}
}

func TestRefusedSongs(t *testing.T) {
	const length = "Player mendukung lagu hingga 10 menit; live stream tidak didukung."
	resize := func(size int64) func(context.Context, string) {
		return func(_ context.Context, audio string) { _ = os.Truncate(audio, size) }
	}
	lasting := func(seconds float64) func(*fakeYouTube) {
		return func(f *fakeYouTube) { f.info = video("", "", seconds) }
	}
	for name, test := range map[string]struct {
		query   string
		change  func(*fakeYouTube)
		status  int
		message string
		asked   int
	}{
		"other site":      {"https://example.com/private", nil, 403, "Domain example.com is not allowed.", 0},
		"other scheme":    {"HTTP://user:pass@youtube.com/", nil, 400, "URL credentials and non-standard ports are not allowed.", 0},
		"unknown song":    {"song", func(f *fakeYouTube) { f.results = nil }, 404, "Lagu tidak ditemukan.", 1},
		"channel":         {"song", func(f *fakeYouTube) { f.results = []youtube.SearchResult{{ID: "UCabcdefghijklmnopqrstuv"}} }, 404, "Lagu tidak ditemukan.", 1},
		"live":            {songA, lasting(0), 422, length, 1},
		"long":            {songA, lasting(601), 422, length, 1},
		"endless":         {songA, lasting(math.Inf(1)), 422, length, 1},
		"without length":  {songA, lasting(math.NaN()), 422, length, 1},
		"empty":           {songA, func(f *fakeYouTube) { f.written = resize(0) }, 422, "Audio kosong atau melebihi batas ukuran player.", 2},
		"large":           {songA, func(f *fakeYouTube) { f.written = resize(24<<20 + 1) }, 422, "Audio kosong atau melebihi batas ukuran player.", 2},
		"known failure":   {songA, func(f *fakeYouTube) { f.failure = apperr.New(403, "Video ini privat.") }, 403, "Video ini privat.", 2},
		"unknown failure": {songA, func(f *fakeYouTube) { f.failure = errors.New("exit status 1") }, 500, "Internal Server Error", 2},
	} {
		songs := newYouTube(t)
		if test.change != nil {
			test.change(songs)
		}
		service := newService(songs, address)
		response := send(newSite(service, nil), "POST", "/api/player/sessions", `{"query":`+quote(test.query)+`}`)
		if response.Code != test.status || message(response) != test.message || len(songs.asked) != test.asked {
			t.Errorf("%s: %d %s after %q", name, response.Code, response.Body, songs.asked)
		}
		if files := songs.leftovers(t); len(files) > 0 {
			t.Errorf("%s: downloads left behind: %v", name, files)
		}
		if len(service.sessions) > 0 || service.pending != 0 {
			t.Errorf("%s: %d sessions and %d pending remain", name, len(service.sessions), service.pending)
		}
	}
}

func TestLongestSong(t *testing.T) {
	songs := newYouTube(t)
	songs.info = video("Long", "", 600)
	songs.written = func(_ context.Context, audio string) { _ = os.Truncate(audio, 24<<20) }
	service := newService(songs, address)
	defer service.Close()
	if song := play(t, newSite(service, nil), songA); song.Size != 24<<20 || song.Duration != 600 {
		t.Errorf("session = %+v", song.track)
	}
}

func TestServerAddress(t *testing.T) {
	songs := newYouTube(t)
	unset := newSite(newService(songs, ""), nil)
	for _, baseURL := range []string{
		`null`, `""`, `5`, `["https://example.com"]`, `"example.com"`, `"javascript:alert(1)"`, `"ftp://example.com"`, `"https://"`,
		`"https://user:pass@example.com"`, `"https://example.com/path"`, `"https://example.com/?key=secret"`, `"https://example.com/#top"`,
	} {
		// Whoever sends the request chooses the Host header.
		response := send(unset, "POST", "http://evil.example/api/player/sessions", `{"query":"song","baseUrl":`+baseURL+`}`)
		if response.Code != 400 || !strings.Contains(message(response), "Atur PLAYER_PUBLIC_URL atau kirim baseUrl.") {
			t.Errorf("%s gave %d %s", baseURL, response.Code, response.Body)
		}
	}
	if len(songs.asked) > 0 {
		t.Errorf("YouTube was asked %q", songs.asked)
	}
	for _, test := range []struct{ configured, sent, page, socket string }{
		{"", "http://127.0.0.1:1337", "http://127.0.0.1:1337/player/", "ws://127.0.0.1:1337/ws/player/"},
		{"", " HTTPS://API.example.com:443/ ", "https://api.example.com/player/", "wss://api.example.com/ws/player/"},
		{address, "http://other.example", address + "/player/", "wss://api.example.com/ws/player/"},
		{address + "/", "not an address", address + "/player/", "wss://api.example.com/ws/player/"},
	} {
		site := newSite(newService(songs, test.configured), nil)
		response := send(site, "POST", "/api/player/sessions", `{"query":"song","baseUrl":`+quote(test.sent)+`}`)
		var answer struct{ Data track }
		_ = json.Unmarshal(response.Body.Bytes(), &answer)
		if song := answer.Data; response.Code != 201 || song.PlayerURL != test.page+song.ID || song.SocketURL != test.socket+song.ID {
			t.Errorf("%q and %q gave %d %s and %s", test.configured, test.sent, response.Code, song.PlayerURL, song.SocketURL)
		}
	}
}

func TestSessionsAreFew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := newService(newYouTube(t), address)
		defer service.Close()
		site := newSite(service, nil)
		first := play(t, site, songA)
		time.Sleep(time.Minute)
		for range 7 {
			play(t, site, songB)
		}
		full := func() *httptest.ResponseRecorder {
			return send(site, "POST", "/api/player/sessions", `{"query":"song"}`)
		}
		if response := full(); response.Code != 503 || message(response) != "Player sedang penuh. Coba lagi setelah beberapa saat." {
			t.Errorf("ninth session gave %d %s", response.Code, response.Body)
		}
		time.Sleep(29*time.Minute - time.Millisecond)
		if response := send(site, "GET", "/player/"+first.ID, ""); response.Code != 200 {
			t.Errorf("the page ended early: %d", response.Code)
		}
		time.Sleep(2 * time.Millisecond)
		if response := send(site, "GET", "/player/"+first.ID, ""); response.Code != 410 {
			t.Errorf("an expired page gave %d", response.Code)
		}
		play(t, site, songA)
		if response := full(); response.Code != 503 {
			t.Errorf("only one session had expired, but got %d", response.Code)
		}
	})
}

func TestPreparationsAreFewer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		songs := newYouTube(t)
		release := make(chan struct{})
		songs.written = func(context.Context, string) { <-release }
		service := newService(songs, address)
		defer service.Close()
		site := newSite(service, nil)
		var preparing sync.WaitGroup
		for range 2 {
			preparing.Go(func() { play(t, site, songA) })
		}
		synctest.Wait()
		if response := send(site, "POST", "/api/player/sessions", `{"query":"song"}`); response.Code != 503 {
			t.Errorf("a third preparation gave %d", response.Code)
		}
		close(release)
		preparing.Wait()
		play(t, site, songB)
	})
}

func TestCancelled(t *testing.T) {
	const cancelled = "Penyiapan audio dibatalkan atau melewati batas waktu."
	synctest.Test(t, func(t *testing.T) {
		songs := newYouTube(t)
		service := newService(songs, address)
		site := newSite(service, nil)

		ctx, leave := context.WithCancel(t.Context())
		songs.written = func(context.Context, string) { leave() }
		// The server writes no answer for them, so this asks the service.
		if _, err := service.prepare(ctx, "song", ""); apperr.Status(err) != 408 || apperr.PublicMessage(err) != cancelled {
			t.Errorf("a listener who left got %v", err)
		}

		songs.written = func(ctx context.Context, _ string) { <-ctx.Done() }
		started := time.Now()
		response := send(site, "POST", "/api/player/sessions", `{"query":"song"}`)
		if waited := time.Since(started); waited != 9*time.Minute || response.Code != 408 || message(response) != cancelled {
			t.Errorf("a slow download got %d %s after %s", response.Code, response.Body, waited)
		}

		if files := songs.leftovers(t); len(files) > 0 || len(service.sessions) > 0 || service.pending != 0 {
			t.Errorf("%v, %d sessions and %d pending remain", files, len(service.sessions), service.pending)
		}
	})
}

func TestClosed(t *testing.T) {
	songs := newYouTube(t)
	service := newService(songs, address)
	site := newSite(service, nil)
	song := play(t, site, songA)
	songs.written = func(context.Context, string) { service.Close() }
	if response := send(site, "POST", "/api/player/sessions", `{"query":"song"}`); response.Code != 503 || message(response) != "Player sedang dimatikan." {
		t.Errorf("a download that ended too late gave %d %s", response.Code, response.Body)
	}
	if response := send(site, "POST", "/api/player/sessions", `{"query":"song"}`); response.Code != 503 {
		t.Errorf("a new session gave %d", response.Code)
	}
	if response := send(site, "GET", "/player/"+song.ID, ""); response.Code != 410 {
		t.Errorf("the page gave %d", response.Code)
	}
	if files := songs.leftovers(t); len(files) > 0 {
		t.Errorf("downloads left behind: %v", files)
	}
}

func TestPage(t *testing.T) {
	const attack = "</script><script>window.injected=true</script>\u2028"
	songs := newYouTube(t)
	songs.info = video(attack, `<img src=x onerror='alert("1")'>&{{track}}`, 19.5)
	service := newService(songs, "http://127.0.0.1:1337")
	defer service.Close()
	site := newSite(service, nil)
	song := play(t, site, songA)
	for _, want := range []string{
		`<h2 class="kt-title">&lt;/script&gt;&lt;script&gt;window.injected=true&lt;/script&gt;` + "\u2028</h2>",
		`<p class="kt-artist">&lt;img src=x onerror=&#39;alert(&quot;1&quot;)&#39;&gt;&amp;{{track}}</p>`,
		`"title":"\u003c/script>\u003cscript>window.injected=true\u003c/script>\u2028","artist":"\u003cimg src=x onerror='alert(\"1\")'>&{{track}}","duration":19.5,`,
		"KOTONEHARA",
	} {
		if !strings.Contains(song.HTML, want) {
			t.Errorf("the card misses %s", want)
		}
	}
	if strings.Contains(song.HTML, "<script>window.injected") {
		t.Error("the title can run scripts")
	}

	response := send(site, "GET", "/player/"+song.ID, "")
	want := `<!doctype html><html lang="id"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">` +
		`<title>Kotonehara Player</title></head><body>` + song.HTML + `</body></html>`
	if response.Code != 200 || response.Body.String() != want {
		t.Errorf("page = %d %.300s", response.Code, response.Body)
	}
	for name, want := range map[string]string{
		"Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store", "Referrer-Policy": "no-referrer",
		"Content-Security-Policy": "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; " +
			"connect-src ws://127.0.0.1:1337 http://127.0.0.1:1337; media-src blob:; base-uri 'none'; frame-ancestors 'none'",
	} {
		if got := response.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}

	for _, id := range []string{strings.Repeat("a", 48), strings.ToUpper(song.ID), song.ID + "0", "x"} {
		response := send(site, "GET", "/player/"+id, "")
		if response.Code != 410 || response.Body.String() != "Sesi player sudah berakhir atau tidak ditemukan. Jalankan playws lagi." ||
			response.Header().Get("Content-Type") != "text/plain; charset=utf-8" || response.Header().Get("Cache-Control") != "no-store" ||
			response.Header().Get("Referrer-Policy") != "no-referrer" || response.Header().Get("Content-Security-Policy") != "" {
			t.Errorf("%s gave %d %v %s", id, response.Code, response.Header(), response.Body)
		}
	}
}

func TestJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		queue := jobs.New(jobs.DefaultLimits, "")
		defer queue.Close()
		service := newService(newYouTube(t), "")
		defer service.Close()
		site := newSite(service, queue)
		ask := func(body string) (int, http.Header, jobs.Snapshot) {
			response := send(site, "POST", "/api/player/jobs", body, "Idempotency-Key", "one-song-request")
			var answer struct{ Data jobs.Snapshot }
			_ = json.Unmarshal(response.Body.Bytes(), &answer)
			return response.Code, response.Header(), answer.Data
		}
		status, header, job := ask(`{"query":" song ","baseUrl":"http://127.0.0.1:1337"}`)
		if status != 202 || job.State != jobs.Queued || header.Get("Location") != "/api/jobs/"+job.ID || header.Get("Retry-After") != "3" ||
			header.Get("Cache-Control") != "no-store" {
			t.Fatalf("answer = %d %v %+v", status, header, job)
		}
		synctest.Wait()
		if _, _, again := ask(`{"query":"song","baseUrl":"http://127.0.0.1:1337"}`); again.ID != job.ID || again.State != jobs.Ready {
			t.Errorf("the same request started another job: %+v", again)
		}
		if status, _, _ := ask(`{"query":"other song","baseUrl":"http://127.0.0.1:1337"}`); status != 409 {
			t.Errorf("another request with the same key gave %d", status)
		}

		job, err := queue.Get(job.ID)
		if err != nil || job.State != jobs.Ready {
			t.Fatalf("job = %+v, %v", job, err)
		}
		written, _ := web.Encode(job.Result)
		var result struct {
			Kind   string
			Player card
		}
		if err := json.Unmarshal(written, &result); err != nil {
			t.Fatal(err)
		}
		song := result.Player
		if result.Kind != "player" || song.Title != "Song A" || song.PlayerURL != "http://127.0.0.1:1337/player/"+song.ID || !strings.Contains(song.HTML, "KOTONEHARA") {
			t.Errorf("result = %.400s", written)
		}
		if response := send(site, "GET", "/player/"+song.ID, ""); response.Code != 200 || !strings.Contains(response.Body.String(), song.HTML) {
			t.Errorf("page = %d", response.Code)
		}
		queue.Close()
		if response := send(site, "GET", "/player/"+song.ID, ""); response.Code != 410 {
			t.Errorf("the session outlived its job: %d", response.Code)
		}
	})
}

func TestJobWithoutServerAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		queue := jobs.New(jobs.DefaultLimits, "")
		defer queue.Close()
		response := send(newSite(newService(newYouTube(t), ""), queue), "POST", "http://evil.example/api/player/jobs", `{"query":"song"}`)
		var answer struct{ Data jobs.Snapshot }
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != 202 {
			t.Fatalf("answer = %d %s", response.Code, response.Body)
		}
		synctest.Wait()
		if job, err := queue.Get(answer.Data.ID); err != nil || job.State != jobs.Failed || !strings.Contains(job.Error, "PLAYER_PUBLIC_URL") {
			t.Errorf("job = %+v, %v", job, err)
		}
	})
}

func TestInvalidJobs(t *testing.T) {
	queue := jobs.New(jobs.DefaultLimits, "")
	defer queue.Close()
	songs := newYouTube(t)
	site := newSite(newService(songs, address), queue)
	for _, body := range []string{
		``, `{}`, `[]`, `{"query":5}`, `{"query":" "}`, `{"query":"` + strings.Repeat("x", 501) + `"}`, `{"Query":"song"}`,
		`{"query":"song","limit":1}`, `{"query":"song","baseUrl":null}`, `{"query":"song","baseUrl":5}`,
		`{"query":"song","baseUrl":"https://` + strings.Repeat("x", 2048) + `"}`,
	} {
		response := send(site, "POST", "/api/player/jobs", body)
		if response.Code != 400 || message(response) != "Body harus berisi query lagu dan baseUrl opsional." {
			t.Errorf("%.40s gave %d %s", body, response.Code, response.Body)
		}
	}
	queue.Close()
	if len(songs.asked) > 0 {
		t.Errorf("YouTube was asked %q", songs.asked)
	}
}
