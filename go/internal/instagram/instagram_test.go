package instagram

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
	unavailable = `{"status":"fail","message":"Media Instagram tidak tersedia untuk akses publik."}`
	notPost     = `{"status":"fail","message":"Tautan ini tidak menuju postingan Instagram. Gunakan tautan foto, video, atau reel; profil dan story tidak didukung."}`
	broken      = `{"status":"error","message":"Gagal mengambil media Instagram. Coba lagi sebentar."}`
	occupied    = `{"status":"error","message":"Instagram sedang sibuk. Coba lagi sebentar."}`
	busy        = `{"status":"error","message":"Server sedang memproses banyak permintaan. Coba lagi sebentar lagi."}`
)

// program is a stand-in for one of the extractors.
type program struct {
	stdout string
	stderr string // When set, the program prints this too and fails.
	wait   bool   // Finish only when the file "go" exists.
}

// instagram stands in for the programs, the servers with the media and the home
// helper.
type instagram struct {
	script, ytdlp program
	home          *reply // Of the home helper, if the owner set one up.

	directory string
	sent      []string // What the home helper was asked.
	lock      sync.Mutex
	measured  []string // Files whose size was asked for.
}

// reply is an answer of the home helper. Without a status it is offline.
type reply struct {
	status int
	body   string
}

const (
	helperHost = "100.64.0.1:20129"
	token      = "fixture-token-0123456789-0123456789-0123456"
)

func (i *instagram) path(name string) string { return filepath.Join(i.directory, name) }

func (i *instagram) write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(i.path(name), []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
}

// server mounts the routes like the app does.
func (i *instagram) server(t *testing.T, processes *limiter.Limiter) http.Handler {
	t.Helper()
	i.directory = t.TempDir()
	for name, fake := range map[string]program{"python": i.script, "yt-dlp": i.ytdlp} {
		steps := "#!/bin/sh\nprintf '%s\\n' \"${0##*/}\" \"$@\" '' >>\"${0%/*}/runs\"\n"
		if fake.wait {
			steps += "until [ -e \"${0%/*}/go\" ]; do sleep 0.01; done\n"
		}
		steps += "cat \"$0.out\"\ncat \"$0.err\" >&2\n"
		if fake.stderr != "" {
			steps += "exit 1\n"
		}
		i.write(t, name, steps)
		i.write(t, name+".out", fake.stdout)
		i.write(t, name+".err", fake.stderr)
	}
	i.write(t, "snapinsta.py", "")
	i.write(t, "runs", "")

	media := func(w http.ResponseWriter, r *http.Request) {
		i.lock.Lock()
		defer i.lock.Unlock()
		i.measured = append(i.measured, r.Method+" "+r.URL.Path)
		if r.Header.Get("Accept") != "*/*" || r.Header.Get("User-Agent") != "node-fetch/1.0 (+https://github.com/bitinn/node-fetch)" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/moved.mp4":
			w.Header().Set("Location", "/video.mp4")
			w.WriteHeader(http.StatusFound)
		case "/refused.mp4":
			w.WriteHeader(http.StatusForbidden)
		case "/huge.mp4":
			w.Header().Set("Content-Length", "9007199254740992")
		case "/unknown.mp4":
		default:
			w.Header().Set("Content-Length", "1024")
		}
	}
	t.Chdir(i.directory) // The script can be given relative to the working directory.
	internet := fakeweb.Web{"cdn.example.com": media, "127.0.0.1": media}
	if i.home != nil && i.home.status != 0 {
		internet[helperHost] = func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			i.sent = append(i.sent, r.Method+" "+r.URL.Path+" "+r.Header.Get("Content-Type")+" "+string(body))
			w.WriteHeader(i.home.status)
			_, _ = io.WriteString(w, i.home.body)
		}
	}
	return i.mount(internet, processes)
}

func (i *instagram) mount(internet fakeweb.Web, processes *limiter.Limiter) http.Handler {
	settings := map[string]string{}
	if i.home != nil {
		settings = map[string]string{"HOME_HELPER_URL": "http://" + helperHost, "HOME_HELPER_TOKEN": token}
	}
	helper := homehelper.New(func(name string) string { return settings[name] })
	helper.HTTP = internet.HTTP()
	client := internet.Client()
	return web.NewServer(web.Group{
		Prefix: "/api/instagram",
		Use:    []web.Middleware{web.ValidateQuery, web.PublicURL(client, "instagram.com", "instagr.am")},
		Routes: New(client, helper, i.path("yt-dlp"), i.path("python"), "snapinsta.py", processes).Routes(),
	})
}

// logged returns what the server logs while do runs.
func logged(do func()) string {
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	do()
	return log.String()
}

func ask(t *testing.T, handler http.Handler, address string) (status int, body string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), "GET", "/api/instagram?url="+url.QueryEscape(address), nil))
	return recorder.Code, recorder.Body.String()
}

func (i *instagram) get(t *testing.T, address string) (status int, body string) {
	t.Helper()
	return ask(t, i.server(t, limiter.New(1, 0, time.Second)), address)
}

// runs are the programs that were started, each with its arguments.
func (i *instagram) runs(t *testing.T) [][]string {
	t.Helper()
	noted, err := os.ReadFile(i.path("runs"))
	if err != nil {
		t.Fatal(err)
	}
	var runs [][]string
	for run := range strings.SplitSeq(strings.TrimSuffix(string(noted), "\n\n"), "\n\n") {
		if run != "" {
			runs = append(runs, strings.Split(run, "\n"))
		}
	}
	return runs
}

func TestParameters(t *testing.T) {
	fake := &instagram{}
	server := fake.server(t, limiter.New(1, 0, time.Second))
	for query, want := range map[string]struct {
		status  int
		message string
	}{
		"":                        {400, "URL is required"},
		"?url=":                   {400, `Parameter \"url\" must be a non-empty string.`},
		"?url=https://google.com": {403, "Domain google.com is not allowed."},
		"?url=https://instagram.com/p/1&url=https://instagram.com/p/2": {400, `Parameter \"url\" must be a non-empty string.`},
	} {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), "GET", "/api/instagram"+query, nil))
		if body := `{"status":"fail","message":"` + want.message + `"}`; recorder.Code != want.status || recorder.Body.String() != body {
			t.Errorf("%q gave %d %s, want %d %s", query, recorder.Code, recorder.Body, want.status, body)
		}
	}
	if runs := fake.runs(t); runs != nil {
		t.Errorf("started %q", runs)
	}
}

func TestAlbumFromTheScript(t *testing.T) {
	fake := &instagram{script: program{stdout: `{"status":"ok","source_url":"x","media_links":[
		{"url":"https://cdn.example.com/1","text":"Download Video"},{"url":"https://cdn.example.com/2?a=1&b=2","text":"Download PHOTO"},
		{"url":"https://cdn.example.com/3","text":null,"title":"Photo"},{"url":"https://cdn.example.com/4.webp?x"},
		{"url":"https://cdn.example.com/5.JPG"},{"url":"https://cdn.example.com/6.jpeg"},{"url":"https://cdn.example.com/7.png"},
		{"url":""},{"text":"photo"},{"url":5},null,{"url":"bukan alamat"}]}`}}
	// The script gets the link as it was given.
	const address = "https://WWW.instagram.com/p/123/?img_index=1"
	status, body := fake.get(t, address)
	want := `{"status":"success","data":{"thumbnail":"https://cdn.example.com/2?a=1&b=2","photos":[` +
		`{"url":"https://cdn.example.com/2?a=1&b=2","size":1024,"fSize":"1.0 KB"},{"url":"https://cdn.example.com/3","size":1024,"fSize":"1.0 KB"},` +
		`{"url":"https://cdn.example.com/4.webp?x","size":1024,"fSize":"1.0 KB"},{"url":"https://cdn.example.com/5.JPG","size":1024,"fSize":"1.0 KB"},` +
		`{"url":"https://cdn.example.com/6.jpeg","size":1024,"fSize":"1.0 KB"},{"url":"https://cdn.example.com/7.png","size":1024,"fSize":"1.0 KB"}],"videos":[` +
		`{"url":"https://cdn.example.com/1","size":1024,"fSize":"1.0 KB"},{"url":"bukan alamat","size":0,"fSize":"0 B"}]}}`
	if status != 200 || body != want {
		t.Errorf("got  %d %s\nwant     %s", status, body, want)
	}
	if runs, want := fake.runs(t), []string{"python", fake.path("snapinsta.py"), address}; len(runs) != 1 || !slices.Equal(runs[0], want) {
		t.Errorf("started %q, want %q", runs, want)
	}
}

func TestUnknownSizes(t *testing.T) {
	fake := &instagram{script: program{stdout: `{"status":"ok","media_links":[
		{"url":"https://cdn.example.com/moved.mp4"},{"url":"https://cdn.example.com/refused.mp4"},{"url":"https://cdn.example.com/huge.mp4"},
		{"url":"https://cdn.example.com/unknown.mp4"},{"url":"https://offline.example.com/a.mp4"},{"url":"http://127.0.0.1/private.mp4"}]}`}}
	status, body := fake.get(t, "https://instagram.com/p/123/")
	if status != 200 || !strings.Contains(body, `"thumbnail":"","photos":[]`) || strings.Count(body, `"size":0,"fSize":"0 B"`) != 6 || len(fake.measured) != 4 {
		t.Errorf("got %d %s after %q", status, body, fake.measured)
	}
}

const (
	oneVideo   = `{"ext":"mp4","url":"https://cdn.example.com/video.mp4","filesize":2048}`
	videoFound = `{"status":"success","data":{"thumbnail":"","photos":[],"videos":[{"url":"https://cdn.example.com/video.mp4","size":2048,"fSize":"2.0 KB"}]}}`
)

func TestFallsBackToYtDlp(t *testing.T) {
	for name, script := range map[string]program{
		"private":     {`{"status":"ok","media_links":[{"url":"https://cdn.example.com/x.mp4"}]}`, `{"message":"Video is private"}`, false},
		"not JSON":    {stdout: "Traceback"},
		"null":        {stdout: "null"},
		"no answer":   {},
		"no success":  {stdout: `{"status":"error","media_links":[{"url":"https://cdn.example.com/x.mp4"}]}`},
		"no links":    {stdout: `{"status":"ok","media_links":[]}`},
		"empty links": {stdout: `{"status":"ok","media_links":[{"url":""},null]}`},
		"odd links":   {stdout: `{"status":"ok","media_links":"x"}`},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &instagram{script: script, ytdlp: program{stdout: oneVideo}}
			if status, body := fake.get(t, "https://instagr.am/reel/DgCTwqAClhW/?tracking=ignored"); status != 200 || body != videoFound {
				t.Errorf("got %d %s, want %s", status, body, videoFound)
			}
			want := []string{
				"yt-dlp", "--ignore-config", "--skip-download", "--dump-single-json", "--no-playlist", "--socket-timeout", "5",
				"--retries", "0", "--no-warnings", "--", "https://www.instagram.com/reel/DgCTwqAClhW/",
			}
			if runs := fake.runs(t); len(runs) != 2 || runs[0][0] != "python" || !slices.Equal(runs[1], want) {
				t.Errorf("started %q, want %q", runs, want)
			}
			// yt-dlp already says what it knows about the size.
			if fake.measured != nil {
				t.Errorf("asked for the size of %q", fake.measured)
			}
		})
	}
	for _, missing := range []string{"snapinsta.py", "python"} {
		fake := &instagram{script: program{stdout: "x"}, ytdlp: program{stdout: oneVideo}}
		server := fake.server(t, limiter.New(1, 0, time.Second))
		if err := os.Remove(fake.path(missing)); err != nil {
			t.Fatal(err)
		}
		if status, body := ask(t, server, "https://instagram.com/p/123"); status != 200 || body != videoFound || len(fake.runs(t)) != 1 {
			t.Errorf("without %s got %d %s after %q", missing, status, body, fake.runs(t))
		}
	}
}

func TestBestVersionOfEveryEntry(t *testing.T) {
	const format = `{"url":"https://cdn.example.com/%s","ext":"%s","width":%d,"height":%d%s}`
	version := func(name, ext string, width, height int, more string) string {
		return fmt.Sprintf(format, name, ext, width, height, more)
	}
	for name, tt := range map[string]struct{ stdout, photos, videos string }{
		"largest complete video": {`{"formats":[` + strings.Join([]string{
			version("low", "mp4", 360, 640, `,"protocol":"https"`), version("silent", "mp4", 1080, 1920, `,"acodec":"none"`), version("dark", "mp4", 1080, 1920, `,"vcodec":"none"`),
			version("stream", "mp4", 1080, 1920, `,"protocol":"m3u8_native"`), version("sound", "m4a", 1080, 1920, ""), version("best", "mp4", 720, 1280, `,"vcodec":"h264","acodec":"aac","protocol":"https"`),
			version("equal", "mp4", 1280, 720, ""), `{"url":"file:///etc/passwd","ext":"mp4","width":9999,"height":9999}`, `{"ext":"mp4","width":9999,"height":9999}`, "null",
		}, ",") + `]}`, "", "best"},
		"the entry itself":     {`{"url":"http://cdn.example.com/own","ext":"jpg","protocol":"http","formats":[` + version("unmeasured", "jpg", 0, 5, "") + `]}`, "own", ""},
		"a version of it":      {`{"url":"https://cdn.example.com/own","ext":"png","width":5,"height":5,"formats":[` + version("larger", "webp", 6, 5, `,"acodec":"none"`) + `]}`, "larger", ""},
		"album":                {`{"url":"https://cdn.example.com/ignored","ext":"jpg","entries":[` + version("1", "jpeg", 1, 1, "") + `,null,{"formats":null},` + version("2", "mp4", 1, 1, "") + `,` + version("3", "png", 1, 1, "") + `]}`, "1 3", "2"},
		"twenty entries":       {`{"entries":[` + strings.Repeat(version("1", "jpg", 1, 1, "")+",", 19) + version("2", "mp4", 1, 1, "") + `]}`, strings.TrimSpace(strings.Repeat("1 ", 19)), "2"},
		"no entries mentioned": {`{"entries":null,"url":"https://cdn.example.com/own","ext":"jpg","filesize":-5}`, "own", ""},
		// A video that never had a sound looks like the half of a stream, except for its container.
		"a video without sound": {`{"url":"https://cdn.example.com/stream","ext":"mp4","container":"mp4_dash","acodec":"none","width":9,"height":9,"formats":[` +
			version("own", "mp4", 0, 0, `,"acodec":"none"`) + `,` + version("dark", "mp4", 9, 9, `,"acodec":"none","vcodec":"none"`) + `,` +
			version("stream", "mp4", 9, 9, `,"acodec":"none","container":"mp4_dash"`) + `]}`, "", "own"},
	} {
		t.Run(name, func(t *testing.T) {
			list := func(names string) string {
				var files []string
				for _, name := range strings.Fields(names) {
					scheme := "https"
					if strings.Contains(tt.stdout, "http://cdn.example.com/"+name) {
						scheme = "http"
					}
					files = append(files, fmt.Sprintf(`{"url":"%s://cdn.example.com/%s","size":0,"fSize":"0 B"}`, scheme, name))
				}
				return strings.Join(files, ",")
			}
			photos, thumbnail := list(tt.photos), ""
			if photos != "" {
				thumbnail = strings.Split(photos, `"`)[3]
			}
			want := `{"status":"success","data":{"thumbnail":"` + thumbnail + `","photos":[` + photos + `],"videos":[` + list(tt.videos) + `]}}`
			fake := &instagram{ytdlp: program{stdout: tt.stdout}}
			if status, body := fake.get(t, "https://instagram.com/tv/123_-a"); status != 200 || body != want {
				t.Errorf("got  %d %s\nwant     %s", status, body, want)
			}
		})
	}
}

func TestNothingFound(t *testing.T) {
	for name, tt := range map[string]struct {
		ytdlp  program
		status int
		body   string
	}{
		"private":            {program{stderr: "ERROR: This account is Private"}, 404, unavailable},
		"login":              {program{stderr: "ERROR: [Instagram] login required"}, 404, unavailable},
		"for some":           {program{stderr: "ERROR: not available to everyone"}, 404, unavailable},
		"for certain people": {program{stderr: "ERROR: It can't be seen by certain audiences."}, 404, unavailable},
		"gone":               {program{stderr: "ERROR: This content isn't available"}, 404, unavailable},
		"another failure":    {program{stdout: oneVideo, stderr: "ERROR: https://cdn.example.com/signed?token=1 failed"}, 503, broken},
		"not JSON":           {program{stdout: "<html>"}, 503, broken},
		"no answer":          {program{}, 503, broken},
		"null":               {program{stdout: "null"}, 404, unavailable},
		"no entries":         {program{stdout: `{"entries":[],"ext":"jpg","url":"https://cdn.example.com/cover.jpg"}`}, 404, unavailable},
		"too many entries":   {program{stdout: `{"entries":[` + strings.Repeat(oneVideo+",", 20) + oneVideo + `]}`}, 503, broken},
		"a private address":  {program{stdout: `{"ext":"mp4","url":"http://127.0.0.1/private.mp4"}`}, 503, broken},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &instagram{ytdlp: tt.ytdlp}
			if status, body := fake.get(t, "https://instagram.com/reels/test/"); status != tt.status || body != tt.body || len(fake.runs(t)) != 2 {
				t.Errorf("got %d %s after %q, want %d %s", status, body, fake.runs(t), tt.status, tt.body)
			}
		})
	}
	// yt-dlp is only asked for posts.
	for _, path := range []string{"", "/", "/natgeo/", "/p/", "/p/1/2", "/stories/natgeo/123/", "/p/a%2Fb", "/p/%41", "/P/1", "/a/b/p/1", "/a%2Fb/p/1", "/share", "/share/a/b", "/share/p/1/2"} {
		fake := &instagram{ytdlp: program{stdout: oneVideo}}
		if status, body := fake.get(t, "https://instagram.com"+path); status != 400 || body != notPost || len(fake.runs(t)) != 1 {
			t.Errorf("%q gave %d %s after %q", path, status, body, fake.runs(t))
		}
	}
}

const (
	foundAtHome = `{"entries":[
		{"thumbnail":"https://scontent-cgk2-1.cdninstagram.com/photo.jpg?a=1&b=2","formats":[]},
		{"thumbnail":"https://scontent-cgk2-1.cdninstagram.com/cover.jpg","formats":[
			{"url":"https://scontent-cgk2-1.cdninstagram.com/sound.m4a","ext":"m4a","protocol":"https","container":"m4a_dash","vcodec":"none","acodec":"mp4a.40.5"},
			{"url":"https://scontent-cgk2-1.cdninstagram.com/video.mp4","ext":"mp4","protocol":"https","container":null,"width":null,"height":null,"vcodec":null,"acodec":null},
			{"url":"https://scontent-cgk2-1.cdninstagram.com/again.mp4","ext":"mp4","protocol":"https"},
			{"url":"https://scontent-cgk2-1.cdninstagram.com/stream.mp4","ext":"mp4","protocol":"https","container":"mp4_dash","width":1080,"height":1920,"vcodec":"vp09","acodec":"none"}]},
		{"thumbnail":"https://scontent-cgk2-1.cdninstagram.com/cover2.jpg","formats":[
			{"url":"https://scontent.xx.fbcdn.net/silent.mp4","ext":"mp4","protocol":"https","acodec":"none"},
			{"url":"https://scontent.xx.fbcdn.net/stream.mp4","ext":"mp4","protocol":"https","container":"mp4_dash","width":720,"height":1280,"acodec":"none"}]},
		{"thumbnail":"https://scontent-cgk2-1.cdninstagram.com/cover3.jpg","formats":[
			{"url":"https://scontent.xx.fbcdn.net/half.mp4","ext":"mp4","protocol":"https","container":"mp4_dash","acodec":"none"}]}]}`
	homePost = `{"status":"success","data":{"thumbnail":"https://scontent-cgk2-1.cdninstagram.com/photo.jpg?a=1&b=2","photos":[` +
		`{"url":"https://scontent-cgk2-1.cdninstagram.com/photo.jpg?a=1&b=2","size":0,"fSize":"0 B"}],"videos":[` +
		`{"url":"https://scontent-cgk2-1.cdninstagram.com/video.mp4","size":0,"fSize":"0 B"},` +
		`{"url":"https://scontent.xx.fbcdn.net/silent.mp4","size":0,"fSize":"0 B"}]}}`
)

// Instagram refuses Heroku, so the owner's home asks for the post.
func TestAsksFromHome(t *testing.T) {
	for link, page := range map[string]string{
		"https://instagr.am/reel/DgCTwqAClhW/?igsh=tracking":                "/reel/DgCTwqAClhW/",
		"https://WWW.instagram.com/p/123_-a":                                "/p/123_-a",
		"https://www.instagram.com/marvelskies.fc/reel/CWqAgUZgCku/?igsh=1": "/reel/CWqAgUZgCku/",
		// What the share button gives does not name the post. Home finds out which one it is.
		"https://www.instagram.com/share/BAx_1-z?igsh=1": "/share/BAx_1-z",
		"https://instagram.com/share/reel/BAx_1-z/":      "/share/reel/BAx_1-z/",
		"https://www.instagram.com/share/p/BAx_1-z":      "/share/p/BAx_1-z",
	} {
		fake := &instagram{ytdlp: program{stdout: oneVideo}, home: &reply{200, foundAtHome}}
		log := logged(func() {
			if status, body := fake.get(t, link); status != 200 || body != homePost {
				t.Errorf("got  %d %s\nwant     %s", status, body, homePost)
			}
		})
		if want := []string{`POST /instagram application/json {"url":"https://www.instagram.com` + page + `"}`}; !slices.Equal(fake.sent, want) {
			t.Errorf("the helper got %q, want %q", fake.sent, want)
		}
		if runs := fake.runs(t); len(runs) != 1 || runs[0][0] != "python" || log != "" {
			t.Errorf("started %q and logged %s", runs, log)
		}
	}
	// The script is quicker, and home is not asked for what is no post.
	fake := &instagram{script: program{stdout: `{"status":"ok","media_links":[{"url":"https://cdn.example.com/1.mp4"}]}`}, home: &reply{200, foundAtHome}}
	if status, _ := fake.get(t, "https://instagram.com/p/123/"); status != 200 || fake.sent != nil {
		t.Errorf("got %d after asking home for %q", status, fake.sent)
	}
	fake = &instagram{home: &reply{200, foundAtHome}}
	if status, body := fake.get(t, "https://instagram.com/stories/natgeo/123/"); status != 400 || body != notPost || fake.sent != nil {
		t.Errorf("got %d %s after asking home for %q", status, body, fake.sent)
	}
}

func TestAnswersFromHome(t *testing.T) {
	const failed = `msg="Instagram home lookup failed" `
	detail := func(text string) *reply {
		return &reply{422, fmt.Sprintf(`{"error":"lookup_failed","detail":%q}`, "ERROR: [Instagram] 123: "+text)}
	}
	file := func(link string) *reply {
		return &reply{200, fmt.Sprintf(`{"entries":[{"formats":[{"url":%q,"ext":"mp4","protocol":"https"}]}]}`, link)}
	}
	for name, tt := range map[string]struct {
		home   *reply
		status int
		body   string
		log    string
	}{
		// What home cannot see is not public.
		"nothing to see":   {detail("Instagram sent an empty media response. Check if this post is accessible in your browser without being logged-in."), 404, unavailable, ""},
		"for adults":       {detail("Restricted Video: You must be 18 years old or over to see this video. Use --cookies for the authentication"), 404, unavailable, ""},
		"for followers":    {detail("This content is only available for registered users who follow this account"), 404, unavailable, ""},
		"for some":         {detail("This content isn't available to everyone"), 404, unavailable, ""},
		"no media":         {&reply{200, `{"entries":[{"thumbnail":null,"formats":[]}]}`}, 404, unavailable, ""},
		"no entries":       {&reply{200, "null"}, 404, unavailable, ""},
		"a shared profile": {&reply{422, `{"error":"not_a_post"}`}, 400, notPost, ""},
		// Whoever asked opens the links.
		"a foreign link":      {file("https://evil.example/a.mp4"), 503, broken, ""},
		"a similar name":      {file("https://evilcdninstagram.com/a.mp4"), 503, broken, ""},
		"an insecure link":    {file("http://scontent.cdninstagram.com/a.mp4"), 503, broken, ""},
		"a foreign photo":     {&reply{200, `{"entries":[{"thumbnail":"https://evil.example/a.jpg"}]}`}, 503, broken, ""},
		"too many entries":    {&reply{200, `{"entries":[` + strings.Repeat("{},", 20) + `{}]}`}, 503, broken, ""},
		"a link to no server": {file("https://%zz"), 503, broken, ""},
		// Without an answer about the post, this server tries by itself.
		"offline":          {&reply{}, 200, videoFound, failed + "error=request_failed"},
		"broken":           {&reply{500, "{}"}, 200, videoFound, failed + "error=request_failed"},
		"garbage":          {&reply{200, "<html>"}, 200, videoFound, failed + "error=request_failed"},
		"an older version": {&reply{404, `{"error":"not_found"}`}, 200, videoFound, failed + "status=404 error=not_found"},
		"busy":             {&reply{429, `{"error":"busy"}`}, 200, videoFound, failed + "status=429 error=busy"},
		"slow":             {&reply{422, `{"error":"lookup_failed","detail":"timeout"}`}, 200, videoFound, failed + "status=422 error=lookup_failed detail=timeout"},
		"refused, too": {detail("The webpage request was redirected to the login page. You have exceeded the rate-limit for accessing posts anonymously"), 200, videoFound,
			failed + `status=422 error=lookup_failed detail="ERROR: [Instagram] 123: The webpage request was redirected to the login page.`},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &instagram{ytdlp: program{stdout: oneVideo}, home: tt.home}
			log := logged(func() {
				if status, body := fake.get(t, "https://instagram.com/p/123/"); status != tt.status || body != tt.body {
					t.Errorf("got %d %s, want %d %s", status, body, tt.status, tt.body)
				}
			})
			if !strings.Contains(log, tt.log) || (tt.log == "" && strings.Contains(log, failed)) || strings.Contains(log, token) || strings.Contains(log, helperHost) {
				t.Errorf("logged %s\nwant %s", log, tt.log)
			}
			if own := len(fake.runs(t)) == 2; own != (tt.log != "") {
				t.Errorf("started %q", fake.runs(t))
			}
		})
	}
	// Without a helper there is nothing to warn about.
	fake := &instagram{ytdlp: program{stdout: oneVideo}}
	if log := logged(func() { fake.get(t, "https://instagram.com/p/123/") }); log != "" {
		t.Errorf("logged %s", log)
	}
}

// yt-dlp would take the code of a share link for that of a post.
func TestShareLinkNeedsHome(t *testing.T) {
	for name, home := range map[string]*reply{"no helper": nil, "offline": {}, "an older version": {400, `{"error":"invalid_url"}`}} {
		fake := &instagram{ytdlp: program{stdout: oneVideo}, home: home}
		if status, body := fake.get(t, "https://www.instagram.com/share/reel/BAx_1-z/"); status != 503 || body != broken || len(fake.runs(t)) != 1 {
			t.Errorf("%s: got %d %s after %q, want %s", name, status, body, fake.runs(t), broken)
		}
	}
}

// Heroku cuts a request off after 30 seconds.
func TestGivesUpEarlyEnough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		silent := fakeweb.Web{helperHost: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }}
		fake := &instagram{directory: t.TempDir(), home: &reply{}}
		t.Chdir(fake.directory)
		waited := func(processes *limiter.Limiter) time.Duration {
			started := time.Now()
			if status, body := ask(t, fake.mount(silent, processes), "https://instagram.com/p/123/"); status != 503 || body != broken {
				t.Errorf("got %d %s, want %s", status, body, broken)
			}
			return time.Since(started)
		}
		if got := waited(limiter.New(1, 0, time.Second)); got != 16*time.Second {
			t.Errorf("waited %v for home, want 16 s", got)
		}
		fake.write(t, "snapinsta.py", "")
		processes, done := limiter.New(1, 5, time.Minute), make(chan struct{})
		go processes.Do(t.Context(), func() error { <-done; return nil })
		synctest.Wait()
		if got := waited(processes); got != 28*time.Second {
			t.Errorf("waited %v for a free place, want 28 s", got)
		}
		close(done)
	})
}

func TestOthersWaitForTheirTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		working := 0
		slow := fakeweb.Web{helperHost: func(w http.ResponseWriter, _ *http.Request) {
			if working++; working > 1 {
				t.Error("two lookups at once")
			}
			time.Sleep(10 * time.Second)
			working--
			_, _ = io.WriteString(w, foundAtHome)
		}}
		fake := &instagram{directory: t.TempDir(), home: &reply{}}
		t.Chdir(fake.directory)
		server, started := fake.mount(slow, limiter.New(1, 0, time.Second)), time.Now()
		var done sync.WaitGroup
		for number, want := range []struct {
			after  time.Duration
			status int
			body   string
		}{
			{10 * time.Second, 200, homePost},
			{20 * time.Second, 200, homePost},
			{15 * time.Second, 503, occupied}, // Its answer would come too late for Heroku.
			{0, 503, occupied},                // Enough others wait already.
		} {
			done.Go(func() {
				status, body := ask(t, server, "https://instagram.com/p/123/")
				if after := time.Since(started); after != want.after || status != want.status || body != want.body {
					t.Errorf("request %d got %d %s after %v, want %d after %v", number+1, status, body, after, want.status, want.after)
				}
			})
			synctest.Wait()
		}
		done.Wait()
	})
}

func TestBusyServer(t *testing.T) {
	processes := limiter.New(1, 0, time.Second)
	_ = processes.Do(t.Context(), func() error {
		fake := &instagram{}
		server := fake.server(t, processes)
		for range 2 { // A refusal frees Instagram's own slot, too.
			if status, body := ask(t, server, "https://instagram.com/p/123/"); status != 503 || body != busy {
				t.Errorf("got %d %s, want %s", status, body, busy)
			}
		}
		return nil
	})
}
