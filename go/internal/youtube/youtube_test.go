package youtube

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/config"
	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/jobs"
	"github.com/sanxlab/hararest/go/internal/web"
)

// A link to a video, and what yt-dlp gets for it.
const (
	video     = "https://youtu.be/jNQXAC9IVRw"
	videoPage = "https://www.youtube.com/watch?v=jNQXAC9IVRw"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// program writes a shell script that stands in for a real program and records
// how it is called.
func program(t *testing.T, name, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	// Some shells write line by line; the lock keeps calls at the same time apart.
	record := "#!/bin/sh\n{ flock 9; printf '%s\\n' \"$@\" '' >&9; } 9>>\"$0.calls\"\n"
	if err := os.WriteFile(path, []byte(record+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// calls lists the arguments of every call of a program.
func calls(t *testing.T, path string) [][]string {
	t.Helper()
	content, err := os.ReadFile(path + ".calls")
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var calls [][]string
	for call := range strings.SplitSeq(strings.TrimSuffix(string(content), "\n\n"), "\n\n") {
		if call != "" {
			calls = append(calls, strings.Split(call, "\n"))
		}
	}
	return calls
}

// setup makes a service whose yt-dlp is a script. The script finds the value
// of -o with an extension of its choice through file, as in "$(file mp4)".
func setup(t *testing.T, script string, change ...func(*Options)) *Service {
	t.Helper()
	options := Options{
		Settings: config.YouTube{Concurrency: 2, TmpDir: t.TempDir(), CookiePath: filepath.Join(t.TempDir(), "cookies.txt")},
		Python:   "/does/not/exist", LyricsScript: "lyrics.py",
		Client: fakeweb.Web{}.Client(), Helper: homehelper.New(func(string) string { return "" }),
		Restart: func() { t.Error("asked for a restart") },
	}
	options.Settings.Path = program(t, "yt-dlp", `
for argument; do [ "$previous" = -o ] && template=$argument; previous=$argument; done
file() { echo "${template%'%(ext)s'}$1"; }
`+script)
	for _, change := range change {
		change(&options)
	}
	return New(options)
}

// server answers like package app: the module behind the shared checks.
func server(t *testing.T, s *Service) http.Handler {
	queue := jobs.New(jobs.DefaultLimits, filepath.Join(s.settings.TmpDir, "jobs"))
	t.Cleanup(queue.Close)
	return web.NewServer(
		web.Group{Prefix: "/api/jobs", Routes: queue.Routes()},
		web.Group{Prefix: "/api/youtube", Use: []web.Middleware{web.JSONBody}, Routes: []web.Route{
			{Method: "POST", Path: "/jobs", Handler: s.CreateJob(queue)},
		}},
		web.Group{Prefix: "/api/youtube", Use: []web.Middleware{web.ValidateQuery, web.PublicURL(s.client, "youtube.com", "youtu.be")}, Routes: s.Routes()},
	)
}

func get(t *testing.T, s *Service, path string, parameters ...string) *httptest.ResponseRecorder {
	t.Helper()
	query := url.Values{}
	for i := 0; i < len(parameters); i += 2 {
		query.Set(parameters[i], parameters[i+1])
	}
	recorder := httptest.NewRecorder()
	server(t, s).ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), "GET", "/api/youtube"+path+"?"+query.Encode(), nil))
	return recorder
}

func expect(t *testing.T, got *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if got.Code != status || got.Body.String() != body {
		t.Errorf("got %d %s\nwant %d %s", got.Code, got.Body, status, body)
	}
}

const hidden = `{"status":"error","message":"Internal Server Error"}`

// files lists what is left in the working directory.
func files(t *testing.T, s *Service) []string {
	t.Helper()
	entries, err := os.ReadDir(s.settings.TmpDir)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range entries {
		if entry.Name() != "jobs" {
			names = append(names, entry.Name())
		}
	}
	return names
}

func await(t *testing.T, what string, ready func() bool) {
	t.Helper()
	for range 1000 {
		if ready() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s did not happen", what)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// journal is what the module logs during a test.
type journal struct {
	lock sync.Mutex
	text bytes.Buffer
}

func (j *journal) Write(text []byte) (int, error) {
	j.lock.Lock()
	defer j.lock.Unlock()
	return j.text.Write(text)
}

func (j *journal) String() string {
	j.lock.Lock()
	defer j.lock.Unlock()
	return j.text.String()
}

func record(t *testing.T) *journal {
	j := &journal{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(j, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return j
}

// expect checks that a message was logged with exactly these details.
func (j *journal) expect(t *testing.T, message string, details map[string]any) {
	t.Helper()
	var seen []string
	for line := range strings.Lines(j.String()) {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		same := entry["msg"] == message
		for _, name := range []string{"msg", "time", "level"} {
			delete(entry, name)
		}
		if same && maps.Equal(entry, details) {
			return
		}
		seen = append(seen, strings.TrimSpace(line))
	}
	t.Errorf("%q with %v was not logged, only\n%s", message, details, strings.Join(seen, "\n"))
}

func (j *journal) refuse(t *testing.T, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(j.String(), secret) {
			t.Errorf("the log shows %q:\n%s", secret, j)
		}
	}
}

func post(t *testing.T, handler http.Handler, body string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), "POST", "/api/youtube/jobs", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(header); i += 2 {
		request.Header.Set(header[i], header[i+1])
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// finish follows a job until it is done.
func finish(t *testing.T, handler http.Handler, accepted *httptest.ResponseRecorder) (job jobs.Snapshot) {
	t.Helper()
	if accepted.Code != http.StatusAccepted {
		t.Fatalf("the job was not accepted: %d %s", accepted.Code, accepted.Body)
	}
	await(t, "the end of the job", func() bool {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest("GET", accepted.Header().Get("Location"), nil))
		var answer struct{ Data jobs.Snapshot }
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		job = answer.Data
		return job.State == jobs.Ready || job.State == jobs.Failed
	})
	return job
}

const described = `{"id": "video123", "title": "Tom & <Jerry>", "description": "Caf\u00e9", "duration": 60.0, "view_count": 100,
	"like_count": null, "comment_count": 5, "upload_date": "20230101", "channel_id": "channel123", "uploader_id": "@handle",
	"uploader": "Channel", "channel_follower_count": 1000, "channel_is_verified": true, "formats": [
	{"ext": "mhtml", "height": 27, "width": 48}, {"ext": "m4a", "height": null, "width": null}, {"ext": "mp4", "height": 1920, "width": 1080},
	{"ext": "mp4", "height": 640, "width": 360}, {"ext": "webm", "height": 256, "width": 144}, {"ext": "mp4", "height": 640, "width": 360},
	{"ext": "mp4", "height": 480}, {"ext": "mp4", "width": 640}, {"ext": "mp4", "height": 720, "width": 1280}]}`

func quoted(text string) string { return "cat <<'END'\n" + text + "\nEND\n" }

func TestInfo(t *testing.T) {
	s := setup(t, quoted(described))
	expect(t, get(t, s, "/info", "url", video), 200, `{"status":"success","data":{"id":"video123","title":"Tom & <Jerry>",`+
		`"thumbnail":"https://i.ytimg.com/vi/video123/maxresdefault.jpg","description":"Café","duration":60,"views":100,"likes":null,"comments":5,`+
		`"uploaded":"20230101","channel":{"id":"channel123","handle":"@handle","name":"Channel","subscribers":1000,"verified":true},`+
		`"videos":["360p","480p","720p","1080p"]}}`)
	want := []string{"--js-runtimes", "node", "--socket-timeout", "15", "--retries", "2", "--fragment-retries", "2",
		"--use-extractors", "youtube.*", "--no-playlist", "--playlist-end", "1", "-j", "--", videoPage}
	if got := calls(t, s.settings.Path); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Errorf("yt-dlp got %q, want %q", got, want)
	}
}

// yt-dlp gets the name of a video or a playlist and nothing else of a link.
func TestTheAddressGivenToYtDlp(t *testing.T) {
	s := setup(t, quoted(described))
	for given, want := range map[string]string{
		" HTTPS://YouTube.com:443/watch?v=jNQXAC9IVRw ":                     videoPage,
		"http://m.youtube.com/watch?app=desktop&list=PL1&v=jNQXAC9IVRw&t=5": videoPage,
		"https://youtube.com?v=jNQXAC9IVRw":                                 videoPage,
		"https://www.youtube.com/watch/?v=jNQXAC9IVRw#/logout":              videoPage,
		"https://youtu.be/jNQXAC9IVRw?si=x":                                 videoPage,
		"https://youtu.be/jNQXAC9IVRw).":                                    videoPage, // Copied with the end of a sentence.
		"https://www.youtube.com/shorts/jNQXAC9IVRw?feature=share":          videoPage,
		"https://www.youtube.com/live/jNQXAC9IVRw":                          videoPage,
		"https://www.youtube.com/embed/jNQXAC9IVRw":                         videoPage,
		"https://www.youtube.com/v/jNQXAC9IVRw":                             videoPage,
		"https://music.youtube.com/watch?v=jNQXAC9IVRw&si=x":                "https://music.youtube.com/watch?v=jNQXAC9IVRw",
		"https://youtube.com/playlist?si=x&list=PL-a_1":                     "https://www.youtube.com/playlist?list=PL-a_1",
		"https://www.youtube.com/watch?list=PL-a_1":                         "https://www.youtube.com/playlist?list=PL-a_1",
		"https://music.youtube.com/playlist?list=OLAK5uy_1":                 "https://music.youtube.com/playlist?list=OLAK5uy_1",
		"https://youtube.com/clip/Ugkx-a_1?si=x":                            "https://www.youtube.com/clip/Ugkx-a_1",
	} {
		before := len(calls(t, s.settings.Path))
		_, err := s.Info(t.Context(), given)
		s.DownloadAudio(t.Context(), given, Download{}) // Fails: this yt-dlp writes no file.
		got := calls(t, s.settings.Path)[before:]
		if err != nil || len(got) != 2 {
			t.Errorf("%q gave %v after %q", given, err, got)
		}
		for _, call := range got {
			if last := call[len(call)-1]; last != want {
				t.Errorf("%q was given to yt-dlp as %q, want %q", given, last, want)
			}
		}
	}
}

// With the cookies of our account, /logout ends their login. yt-dlp also opens
// addresses that are hidden in others, and pages that lead to any other site.
func TestRefusesOtherPagesOfYouTube(t *testing.T) {
	s := setup(t, saveBoth)
	handler := server(t, s)
	const want = `{"status":"fail","message":"Link ini tidak menunjuk ke video atau playlist YouTube."}`
	for _, link := range []string{
		"https://www.youtube.com/logout", "https://www.youtube.com/logout?v=jNQXAC9IVRw", "https://www.youtube.com/logout#/watch?v=jNQXAC9IVRw",
		"https://www.youtube.com/@x/../logout", "https://www.youtube.com/@x/%2e%2e/logout", "https://www.youtube.com/watch/%2e%2e/logout?v=jNQXAC9IVRw",
		"https://www.youtube.com/embed/jNQXAC9IVRw/../../logout",
		"https://consent.youtube.com/m?continue=https://www.youtube.com/@x/../logout",
		"https://www.youtube.com/redirect?q=http://127.0.0.1/&v=jNQXAC9IVRw", "https://www.youtube.com/attribution_link?u=/logout",
		"https://www.youtube.com/", "https://www.youtube.com/@x", "https://www.youtube.com/watch?v=short", "https://www.youtube.com/playlist?list=",
		"https://youtu.be/", "https://youtu.be/logout",
	} {
		for _, path := range []string{"/info", "/audio", "/video"} {
			if got := get(t, s, path, "url", link); got.Code != 400 || got.Body.String() != want {
				t.Errorf("%s for %s: got %d %s", path, link, got.Code, got.Body)
			}
		}
		if got := post(t, handler, `{"url":"`+link+`","format":"audio"}`); got.Code != 400 || got.Body.String() != want {
			t.Errorf("a job for %s: got %d %s", link, got.Code, got.Body)
		}
	}
	// yt-dlp reads this host as 127.0.0.1, browsers as youtube.com.
	broken := `http://youtube.com\@127.0.0.1/watch?v=jNQXAC9IVRw`
	_, err := s.Info(t.Context(), broken)
	_, downloadErr := s.DownloadAudio(t.Context(), broken, Download{})
	if err == nil || downloadErr == nil {
		t.Errorf("a broken address gave %v and %v", err, downloadErr)
	}
	if got := calls(t, s.settings.Path); len(got) > 0 {
		t.Errorf("yt-dlp ran: %q", got)
	}
}

// A live stream has no duration, a channel is only ever marked as verified,
// and yt-dlp leaves likes out when it cannot see them.
func TestInfoKeepsNullAndMissingApart(t *testing.T) {
	s := setup(t, quoted(`{"id": "live", "title": "Live", "description": null, "duration": null, "view_count": null, "uploader": "Channel"}`))
	expect(t, get(t, s, "/info", "url", video), 200, `{"status":"success","data":{"id":"live","title":"Live",`+
		`"thumbnail":"https://i.ytimg.com/vi/live/maxresdefault.jpg","description":null,"duration":null,"views":null,"channel":{"name":"Channel"},"videos":[]}}`)
	info, err := s.Info(t.Context(), video)
	if err != nil || info.Duration.Value != 0 || info.Channel.Name.Value != "Channel" {
		t.Errorf("Info() = %+v, %v", info, err)
	}
}

func TestSearch(t *testing.T) {
	s := setup(t, quoted(`{"id": "a1", "title": "One", "thumbnails": [{"url": "https://i.ytimg.com/small.jpg"}, {"url": "https://i.ytimg.com/large.jpg"}], `+
		`"duration": 213.0, "view_count": 1234567, "channel": "Channel", "uploader": "Uploader", "channel_id": "UC1", "url": "https://www.youtube.com/shorts/a1"}

{"id": "b2", "title": "Two", "thumbnails": [], "duration": null, "view_count": null, "channel": null, "uploader": "Uploader"}`))
	expect(t, get(t, s, "/search", "q", "lagu; --exec=evil", "limit", "2"), 200, `{"status":"success","data":[`+
		`{"id":"a1","title":"One","thumbnail":"https://i.ytimg.com/large.jpg","duration":213,"views":1234567,"channel":{"name":"Channel","id":"UC1"},"url":"https://www.youtube.com/shorts/a1"},`+
		`{"id":"b2","title":"Two","thumbnail":"https://i.ytimg.com/vi/b2/hqdefault.jpg","duration":0,"views":0,"channel":{"name":"Uploader","id":""},"url":"https://www.youtube.com/watch?v=b2"}]}`)
	want := []string{"--js-runtimes", "node", "--socket-timeout", "15", "--retries", "2", "--fragment-retries", "2",
		"--use-extractors", "youtube.*", "ytsearch2:lagu; --exec=evil", "--flat-playlist", "-j", "--no-warnings"}
	if got := calls(t, s.settings.Path); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Errorf("yt-dlp got %q, want %q", got, want)
	}
}

func TestSearchFindsNothing(t *testing.T) {
	s := setup(t, "")
	expect(t, get(t, s, "/search", "q", "zzz"), 200, `{"status":"success","data":[]}`)
	if got := calls(t, s.settings.Path); len(got) != 1 || !slices.Contains(got[0], "ytsearch5:zzz") {
		t.Errorf("yt-dlp got %q, want five results by default", got)
	}
}

func TestRefusesBadParameters(t *testing.T) {
	s := setup(t, "")
	fail := func(message string) string { return `{"status":"fail","message":` + message + `}` }
	limit := fail(`"Parameter \"limit\" must be an integer between 1 and 10."`)
	quality := fail(`"Quality must be a resolution such as 360p or 720p."`)
	for _, tt := range []struct {
		path       string
		parameters []string
		want       string
	}{
		{"/info", nil, fail(`"URL is required"`)},
		{"/video", nil, fail(`"URL is required"`)},
		{"/audio", nil, fail(`"URL is required"`)},
		{"/post", nil, fail(`"URL is required"`)},
		// yt-dlp reads this host as 127.0.0.1, browsers and Node as youtube.com.
		{"/info", []string{"url", `http://youtube.com\@127.0.0.1/v`}, fail(`"Invalid URL format"`)},
		{"/search", nil, fail(`"Search query (q) is required"`)},
		{"/search", []string{"q", ""}, fail(`"Parameter \"q\" must be a non-empty string."`)},
		{"/search", []string{"q", "test", "limit", "abc"}, limit},
		{"/search", []string{"q", "test", "limit", "1.5"}, limit},
		{"/search", []string{"q", "test", "limit", "0"}, limit},
		{"/search", []string{"q", "test", "limit", "11"}, limit},
		{"/video", []string{"url", video, "quality", "abc"}, quality},
		{"/video", []string{"url", video, "quality", "0720p"}, quality},
		{"/video", []string{"url", video, "quality", "72000p"}, quality},
		{"/video", []string{"url", video, "quality", "--exec=evil"}, quality},
	} {
		expect(t, get(t, s, tt.path, tt.parameters...), 400, tt.want)
	}
	if got := calls(t, s.settings.Path); len(got) != 0 {
		t.Errorf("yt-dlp ran: %q", got)
	}
}

// Command lines, cookie paths and what an extractor prints stay private.
func TestHidesWhyYtDlpFailed(t *testing.T) {
	for name, script := range map[string]string{
		"failure":      "echo 'private stderr https://example.com?token=secret' >&2; exit 1",
		"broken JSON":  "echo 'private stdout'",
		"missing file": "echo /private/other.mp3",
	} {
		t.Run(name, func(t *testing.T) {
			log := record(t)
			s := setup(t, script)
			expect(t, get(t, s, "/info", "url", video), 500, hidden)
			expect(t, get(t, s, "/audio", "url", video), 500, hidden)
			expect(t, get(t, s, "/video", "url", video), 500, hidden)
			if name != "missing file" {
				expect(t, get(t, s, "/search", "q", "test"), 500, hidden)
			}
			log.refuse(t, "private", "secret", s.settings.TmpDir, s.settings.CookiePath, "youtu.be")
		})
	}
}

func TestRunsFewProcessesAtOnce(t *testing.T) {
	s := setup(t, `while [ ! -e "$0.gate" ]; do sleep 0.01; done; echo '{"id": "x", "title": "X"}'`)
	var working sync.WaitGroup
	for range 2 {
		working.Go(func() {
			if _, err := s.Info(t.Context(), video); err != nil {
				t.Errorf("Info() = %v", err)
			}
		})
	}
	await(t, "the start of both", func() bool { return len(calls(t, s.settings.Path)) == 2 })
	busy := `{"status":"error","message":"YouTube extractor is busy. Try again shortly."}`
	expect(t, get(t, s, "/info", "url", video), 503, busy)
	expect(t, get(t, s, "/audio", "url", video), 503, busy)
	if err := os.WriteFile(s.settings.Path+".gate", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	working.Wait()
	if _, err := s.Info(t.Context(), video); err != nil {
		t.Errorf("a finished process kept its slot: %v", err)
	}
}

func TestPassesTheTokenProviderAndCookies(t *testing.T) {
	s := setup(t, quoted(described), func(o *Options) { o.Settings.POTProviderURL = "https://pot.example.com" })
	info := func() []string {
		t.Helper()
		if _, err := s.Info(t.Context(), video); err != nil {
			t.Fatal(err)
		}
		all := calls(t, s.settings.Path)
		return all[len(all)-1]
	}
	provider := []string{"--extractor-args", "youtubepot-bgutilhttp:base_url=https://pot.example.com", "--js-runtimes", "node"}
	if got := info(); !slices.Equal(got[:4], provider) {
		t.Errorf("without cookies yt-dlp got %q", got)
	}
	if err := os.WriteFile(s.settings.CookiePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := info(); slices.Contains(got, "--cookies") {
		t.Errorf("an empty cookie file was used: %q", got)
	}
	if err := os.WriteFile(s.settings.CookiePath, []byte("# Netscape HTTP Cookie File\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := info(); !slices.Equal(got[:6], append([]string{"--cookies", s.settings.CookiePath}, provider...)) {
		t.Errorf("with cookies yt-dlp got %q", got)
	}
}

func TestRetriesWithoutCookiesAfter403(t *testing.T) {
	s := setup(t, `case " $* " in *" --cookies "*) echo 'ERROR: HTTP Error 403: Forbidden' >&2; exit 1;; esac
printf again > "$(file mp4)"; file mp4`)
	if err := os.WriteFile(s.settings.CookiePath, []byte("# Netscape HTTP Cookie File\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := get(t, s, "/video", "url", video); got.Code != 200 || got.Body.String() != "again" {
		t.Errorf("got %d %s", got.Code, got.Body)
	}
	if got := calls(t, s.settings.Path); len(got) != 2 || slices.Contains(got[1], "--cookies") {
		t.Errorf("yt-dlp got %q, want a second try without cookies", got)
	}

	// Without cookies there is nothing else to try.
	s = setup(t, `echo 'ERROR: HTTP Error 403: Forbidden' >&2; exit 1`)
	expect(t, get(t, s, "/info", "url", video), 500, hidden)
	if got := calls(t, s.settings.Path); len(got) != 1 {
		t.Errorf("yt-dlp ran %d times, want 1", len(got))
	}
}

const botCheck = `case " $* " in *" --cookies "*) echo '{"id": "x", "title": "X"}'; exit;; esac
echo "ERROR: Sign in to confirm you're not a bot" >&2; exit 1`

func TestRetriesABotCheckWithCookiesFromHome(t *testing.T) {
	requests := 0
	s := setup(t, botCheck, func(o *Options) {
		o.Helper = home(func(w http.ResponseWriter, r *http.Request) { requests++; _, _ = io.WriteString(w, jar("fixture")) })
	})
	if _, err := s.Info(t.Context(), video); err != nil {
		t.Fatal(err)
	}
	if got := calls(t, s.settings.Path); len(got) != 2 || !slices.Equal(got[1][:2], []string{"--cookies", s.settings.CookiePath}) {
		t.Errorf("yt-dlp got %q, want a second try with cookies", got)
	}
	if requests != 1 {
		t.Errorf("the helper got %d requests, want 1", requests)
	}
}

func TestDoesNotRepeatABotCheckWithoutNewCookies(t *testing.T) {
	s := setup(t, botCheck, func(o *Options) {
		o.Helper = home(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) })
	})
	expect(t, get(t, s, "/info", "url", video), 500, hidden)
	if got := calls(t, s.settings.Path); len(got) != 1 {
		t.Errorf("yt-dlp ran %d times, want 1", len(got))
	}
}

// home is a home helper at an allowed address.
func home(handler http.HandlerFunc) *homehelper.Helper {
	helper := homehelper.New(func(name string) string {
		return map[string]string{"HOME_HELPER_URL": "http://100.100.1.2:20129", "HOME_HELPER_TOKEN": strings.Repeat("x", 43)}[name]
	})
	helper.HTTP = fakeweb.Web{"100.100.1.2:20129": handler}.HTTP()
	return helper
}

// jar is a cookie file with a YouTube login.
func jar(value string) string {
	return loggedOut + "#HttpOnly_.youtube.com\tTRUE\t/\tTRUE\t2147483647\tLOGIN_INFO\t" + value + "\n"
}

// loggedOut is a jar after YouTube ended its login.
const loggedOut = "# Netscape HTTP Cookie File\n.youtube.com\tTRUE\t/\tTRUE\t2147483647\t__Secure-3PAPISID\tx\n"

func TestStopsWhenTheClientLeaves(t *testing.T) {
	for _, path := range []string{"/audio", "/video", "/info"} {
		log := record(t)
		s := setup(t, `[ -n "$template" ] && echo part > "$(file part)"; echo > "$0.started"; sleep 30`)
		ctx, leave := context.WithCancel(t.Context())
		go func() {
			defer leave()
			for range 1000 {
				if exists(s.settings.Path + ".started") {
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		started := time.Now()
		recorder := httptest.NewRecorder()
		server(t, s).ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, "GET", "/api/youtube"+path+"?url="+video, nil))
		if took := time.Since(started); took > 10*time.Second {
			t.Errorf("%s went on for %v", path, took)
		}
		if left := files(t, s); len(left) > 0 {
			t.Errorf("%s left %q", path, left)
		}
		if !strings.Contains(log.String(), `"reason":"cancelled"`) {
			t.Errorf("%s logged %s", path, log)
		}
	}
}
