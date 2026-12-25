package youtube

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sanxlab/hararest/go/internal/config"
	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

var tune = song{title: "Lagu Kita", artist: "Penyanyi", album: "Album Satu", duration: 180.5}

// provider is a fake web service that answers in turn and repeats its last
// answer.
type provider struct {
	lock     sync.Mutex
	answers  []http.HandlerFunc
	requests []*http.Request
	times    []time.Time
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.lock.Lock()
	defer p.lock.Unlock()
	answer := p.answers[min(len(p.requests), len(p.answers)-1)]
	p.requests, p.times = append(p.requests, r), append(p.times, time.Now())
	answer(w, r)
}

func (p *provider) count() int {
	p.lock.Lock()
	defer p.lock.Unlock()
	return len(p.requests)
}

// at makes a client that reaches only this provider. An answer of nil drops
// the connection.
func (p *provider) at(host string) *netguard.Client {
	client := fakeweb.Web{host: p.ServeHTTP}.Client()
	next := client.HTTP.Transport
	client.HTTP.Transport = transport(func(r *http.Request) (*http.Response, error) {
		p.lock.Lock()
		dropped := p.answers[min(len(p.requests), len(p.answers)-1)] == nil
		if dropped {
			p.requests, p.times = append(p.requests, r), append(p.times, time.Now())
		}
		p.lock.Unlock()
		if dropped {
			return nil, io.ErrUnexpectedEOF
		}
		return next.RoundTrip(r)
	})
	return client
}

type transport func(*http.Request) (*http.Response, error)

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }

func status(code int, header ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.WriteHeader(code)
	}
}

func text(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, body)
	}
}

// entry is a LRCLIB record of tune with some fields changed; nil leaves one out.
func entry(changes map[string]any) http.HandlerFunc {
	fields := map[string]any{
		"id": 1, "trackName": "LAGU  kita!", "artistName": "penyanyi", "albumName": "album satu", "duration": 182, "instrumental": false,
		"plainLyrics": "Plain one\r\nPlain two\x00\n", "syncedLyrics": nil,
	}
	maps.Copy(fields, changes)
	maps.DeleteFunc(fields, func(name string, value any) bool {
		return value == nil && name != "syncedLyrics" && name != "plainLyrics"
	})
	return text(encoded(fields))
}

func encoded(value any) string {
	content, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(content)
}

const timedLRC = "[ar:Penyanyi]\r\n[00:10.5][01:00]Chorus <00:10.70>now\n[00:01.234] こんにちは 🫪 \n[00:20.00]\n"

var timedLines = []timedLine{{1234, "こんにちは 🫪"}, {10500, "Chorus now"}, {20000, ""}, {60000, "Chorus now"}}

func same(a, b *lyrics) bool {
	return (a == nil) == (b == nil) && (a == nil || a.text == b.text && slices.Equal(a.lines, b.lines))
}

func TestLRCLIB(t *testing.T) {
	plain := &lyrics{text: "Plain one\nPlain two"}
	lrc := strings.TrimSpace(strings.ReplaceAll(timedLRC, "\r\n", "\n"))
	long := strings.Repeat("[00:01.00]", 600) + strings.Repeat("x", 120)
	for name, tt := range map[string]struct {
		answers  []http.HandlerFunc
		want     *lyrics
		failed   bool
		requests int // For the same lookup twice: 1 when it is remembered.
		reason   string
	}{
		"timed lyrics":        {[]http.HandlerFunc{entry(map[string]any{"syncedLyrics": timedLRC})}, &lyrics{lrc, timedLines}, false, 1, "found"},
		"plain lyrics":        {[]http.HandlerFunc{entry(nil)}, plain, false, 1, "found"},
		"invalid second":      {[]http.HandlerFunc{entry(map[string]any{"syncedLyrics": "[00:61.00]Wrong"})}, plain, false, 1, "found"},
		"beyond the end":      {[]http.HandlerFunc{entry(map[string]any{"syncedLyrics": "[00:01.00]Fine\n[03:05.00]Wrong"})}, plain, false, 1, "found"},
		"shifted times":       {[]http.HandlerFunc{entry(map[string]any{"syncedLyrics": "[offset:20]\n[00:01.00]Wrong"})}, plain, false, 1, "found"},
		"blank lines only":    {[]http.HandlerFunc{entry(map[string]any{"syncedLyrics": "[00:01.00]\n[00:02.00] "})}, plain, false, 1, "found"},
		"too long repeated":   {[]http.HandlerFunc{entry(map[string]any{"syncedLyrics": long})}, plain, false, 1, "found"},
		"only invalid times":  {[]http.HandlerFunc{entry(map[string]any{"syncedLyrics": "[ti:x]\n[00:61.00] One\n[1000:00.0001][00:02]Two", "plainLyrics": ""})}, &lyrics{text: "One\nTwo"}, false, 1, "found"},
		"no lyrics":           {[]http.HandlerFunc{entry(map[string]any{"plainLyrics": nil})}, nil, false, 1, "no_lyrics"},
		"instrumental":        {[]http.HandlerFunc{entry(map[string]any{"instrumental": true})}, nil, false, 1, "instrumental"},
		"unknown song":        {[]http.HandlerFunc{status(404)}, nil, false, 1, "not_found"},
		"refused":             {[]http.HandlerFunc{status(403)}, nil, true, 2, "http_error"},
		"error, then fine":    {[]http.HandlerFunc{status(502), entry(nil)}, plain, false, 2, "found"},
		"two errors":          {[]http.HandlerFunc{status(500)}, nil, true, 4, "http_error"},
		"dropped, then fine":  {[]http.HandlerFunc{nil, entry(nil)}, plain, false, 2, "found"},
		"no connection":       {[]http.HandlerFunc{nil}, nil, true, 4, "network_error"},
		"redirect":            {[]http.HandlerFunc{status(302, "Location", "https://example.com/")}, nil, true, 4, "network_error"},
		"login page":          {[]http.HandlerFunc{status(200, "Content-Type", "text/html")}, nil, true, 2, "wrong_content_type"},
		"broken JSON":         {[]http.HandlerFunc{text(`{"private`)}, nil, true, 2, "invalid_json"},
		"too large":           {[]http.HandlerFunc{text(strings.Repeat(" ", 256<<10+1))}, nil, true, 2, "response_too_large"},
		"no album":            {[]http.HandlerFunc{entry(map[string]any{"albumName": nil})}, nil, true, 2, "invalid_record"},
		"no kind":             {[]http.HandlerFunc{entry(map[string]any{"instrumental": nil})}, nil, true, 2, "invalid_record"},
		"wrong type":          {[]http.HandlerFunc{entry(map[string]any{"duration": "182"})}, nil, true, 2, "invalid_record"},
		"another title":       {[]http.HandlerFunc{entry(map[string]any{"trackName": "Lagu Lain"})}, nil, true, 2, "metadata_mismatch"},
		"another artist":      {[]http.HandlerFunc{entry(map[string]any{"artistName": "Orang"})}, nil, true, 2, "metadata_mismatch"},
		"another album":       {[]http.HandlerFunc{entry(map[string]any{"albumName": "Album"})}, nil, true, 2, "metadata_mismatch"},
		"another performance": {[]http.HandlerFunc{entry(map[string]any{"duration": 183})}, nil, true, 2, "metadata_mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				log := record(t)
				web := &provider{answers: tt.answers}
				client := newLRCLIB(web.at("lrclib.net"))
				for range 2 {
					if got, err := client.lookup(t.Context(), tune); !same(got, tt.want) || (err != nil) != tt.failed {
						t.Fatalf("lookup() = %+v, %v, want %+v", got, err, tt.want)
					}
				}
				if web.count() != tt.requests {
					t.Errorf("%d requests, want %d", web.count(), tt.requests)
				}
				if !strings.Contains(log.String(), `"reason":"`+tt.reason+`"`) {
					t.Errorf("logged %s, want %s", log, tt.reason)
				}
				log.refuse(t, "Lagu", "Plain", "private", "lrclib.net")
			})
		})
	}
}

func TestLRCLIBRequest(t *testing.T) {
	web := &provider{answers: []http.HandlerFunc{entry(nil)}}
	client := newLRCLIB(web.at("lrclib.net"))
	track := song{title: "Lagu & Kita?", artist: "Ａ＋Penyanyi", duration: 180.04}
	if _, err := client.lookup(t.Context(), track); err == nil {
		t.Error("another song was accepted")
	}
	request := web.requests[0]
	if want := "https://lrclib.net/api/get?track_name=Lagu+%26+Kita%3F&artist_name=%EF%BC%A1%EF%BC%8BPenyanyi&duration=180.04"; request.URL.String() != want {
		t.Errorf("asked for %s, want %s", request.URL, want)
	}
	for name, want := range map[string]string{
		"Accept": "application/json", "User-Agent": "Hararest/1.0 (https://github.com/sanxlab/hararest)", "Accept-Language": "*",
	} {
		if got := request.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// The service is free: it gets few requests and the time it asks for.
func TestLRCLIBKeepsItsDistance(t *testing.T) {
	for name, tt := range map[string]struct {
		answer http.HandlerFunc
		waits  time.Duration
		again  bool // The first lookup tries again itself.
	}{
		"in a second":  {status(429, "Retry-After", "1"), time.Second, true},
		"at a time":    {status(503, "Retry-After", "Sat, 01 Jan 2000 00:00:02 GMT"), 2 * time.Second, true},
		"in the past":  {status(503, "Retry-After", "Fri, 31 Dec 1999 00:00:00 GMT"), time.Second, true},
		"in a minute":  {status(429, "Retry-After", "60"), time.Minute, false},
		"without time": {status(503), 30 * time.Second, false},
		"nonsense":     {status(503, "Retry-After", "soon"), 30 * time.Second, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				web := &provider{answers: []http.HandlerFunc{tt.answer, entry(nil)}}
				client := newLRCLIB(web.at("lrclib.net"))
				first, err := client.lookup(t.Context(), tune)
				if (first != nil) != tt.again || (err == nil) != tt.again {
					t.Fatalf("lookup() = %+v, %v", first, err)
				}
				if !tt.again {
					time.Sleep(tt.waits - time.Second)
					if _, err := client.lookup(t.Context(), tune); err == nil || web.count() != 1 {
						t.Errorf("asked again too early")
					}
					time.Sleep(1100 * time.Millisecond)
					if _, err := client.lookup(t.Context(), tune); err != nil {
						t.Errorf("lookup() = %v after the pause", err)
					}
				}
				if pause := web.times[1].Sub(web.times[0]); pause < tt.waits || tt.again && pause > tt.waits+100*time.Millisecond {
					t.Errorf("asked again after %v, want %v", pause, tt.waits)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		web := &provider{answers: []http.HandlerFunc{status(404)}}
		client := newLRCLIB(web.at("lrclib.net"))
		var asking sync.WaitGroup
		for i := range 3 {
			asking.Go(func() { _, _ = client.lookup(t.Context(), song{title: fmt.Sprint(i), artist: "a", duration: 9}) })
		}
		asking.Wait()
		for i := range 2 {
			if pause := web.times[i+1].Sub(web.times[i]); pause < 300*time.Millisecond {
				t.Errorf("only %v between two songs", pause)
			}
		}
	})
}

// Some singles are listed under the first of two artists only.
func TestLRCLIBLeadArtist(t *testing.T) {
	single := song{title: "Lagu Kita", artist: "Penyanyi & Teman", album: "Lagu kita", duration: 180}
	for name, tt := range map[string]struct {
		change   func(*song)
		answer   http.HandlerFunc
		found    bool
		requests int // For two lookups.
	}{
		"single":          {func(*song) {}, entry(map[string]any{"albumName": "Lagu Kita"}), true, 2},
		"another version": {func(*song) {}, entry(map[string]any{"albumName": "Lagu Kita", "duration": 200}), false, 4},
		"unknown":         {func(*song) {}, status(404), false, 3},
		"album":           {func(s *song) { s.album = "Album" }, entry(nil), false, 1},
		"three artists":   {func(s *song) { s.artist = "A & B & C" }, entry(nil), false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				web := &provider{}
				web.answers = []http.HandlerFunc{func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("artist_name") != "Penyanyi" {
						w.WriteHeader(404)
						return
					}
					tt.answer(w, r)
				}}
				client, track := newLRCLIB(web.at("lrclib.net")), single
				tt.change(&track)
				for range 2 {
					if got, _ := client.lookup(t.Context(), track); (got != nil) != tt.found {
						t.Errorf("lookup() = %+v", got)
					}
				}
				if web.count() != tt.requests {
					t.Errorf("%d requests, want %d", web.count(), tt.requests)
				}
			})
		})
	}
}

func TestSourcesRefuseUnsuitableSongs(t *testing.T) {
	web := &provider{answers: []http.HandlerFunc{status(404)}}
	records, songs := newLRCLIB(web.at("lrclib.net")), newKugou(web.at("lyrics.kugou.com"))
	for _, track := range []song{
		{"", "a", "", 9}, {"t", "", "", 9}, {"t", "a", "", 0}, {"t", "a", "", 0.5}, {"t", "a", "", 3601}, {"t", "a", "", -1},
		{strings.Repeat("t", 301), "a", "", 9}, {"t", strings.Repeat("a", 301), "", 9}, {"t", "a", strings.Repeat("b", 301), 9},
	} {
		if got, err := records.lookup(t.Context(), track); got != nil || err == nil {
			t.Errorf("LRCLIB lookup(%.20v) = %v, %v", track, got, err)
		}
		if got := songs.lookup(t.Context(), track); got != nil {
			t.Errorf("KuGou lookup(%.20v) = %v", track, got)
		}
	}
	if web.count() > 0 {
		t.Errorf("%d requests, want none", web.count())
	}
}

func TestSourcesForget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tt := range []struct {
			answer http.HandlerFunc
			valid  time.Duration
		}{{entry(nil), 6 * time.Hour}, {status(404), 5 * time.Minute}} {
			web := &provider{answers: []http.HandlerFunc{tt.answer}}
			client := newLRCLIB(web.at("lrclib.net"))
			ask := func(track song) { _, _ = client.lookup(t.Context(), track) }
			ask(tune)
			time.Sleep(tt.valid - time.Second)
			ask(tune)
			if web.count() != 1 {
				t.Errorf("forgot too early")
			}
			time.Sleep(2 * time.Second)
			ask(tune)
			if web.count() != 2 {
				t.Errorf("remembered longer than %v", tt.valid)
			}
		}

		// Only the latest 128 songs are kept.
		web := &provider{answers: []http.HandlerFunc{status(404)}}
		client := newLRCLIB(web.at("lrclib.net"))
		ask := func(i int) { _, _ = client.lookup(t.Context(), song{fmt.Sprint(i), "a", "", 9}) }
		for i := range 129 {
			ask(i)
		}
		ask(1)
		if web.count() != 129 {
			t.Error("forgot one of the latest songs")
		}
		ask(0)
		if web.count() != 130 {
			t.Error("kept more than 128 songs")
		}
	})
}

func TestSourcesStopWhenTheClientLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slow := func(_ http.ResponseWriter, _ *http.Request) { time.Sleep(4 * time.Second) }
		web := &provider{answers: []http.HandlerFunc{slow}}
		records, songs := newLRCLIB(web.at("lrclib.net")), newKugou(web.at("lyrics.kugou.com"))
		for _, ask := range []func(context.Context) *lyrics{
			func(ctx context.Context) *lyrics {
				found, err := records.lookup(ctx, tune)
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("lookup() = %v", err)
				}
				return found
			},
			func(ctx context.Context) *lyrics { return songs.lookup(ctx, tune) },
		} {
			log := record(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			started := time.Now()
			if found := ask(ctx); found != nil || time.Since(started) != time.Second {
				t.Errorf("lookup() = %v after %v", found, time.Since(started))
			}
			cancel()
			if !strings.Contains(log.String(), `"reason":"cancelled"`) {
				t.Errorf("logged %s", log)
			}
			time.Sleep(5 * time.Second)
		}
	})
}

const watch = "https://music.youtube.com/watch?v=dQw4w9WgXcQ"

func at(t *testing.T, raw string) *url.URL {
	t.Helper()
	target, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func TestYTMusic(t *testing.T) {
	line := func(at any, text any) map[string]any { return map[string]any{"timeMs": at, "text": text} }
	reply := func(lines ...map[string]any) string {
		return encoded(map[string]any{"videoId": "dQw4w9WgXcQ", "lines": append([]map[string]any{}, lines...)})
	}
	for name, tt := range map[string]struct {
		output string
		want   *lyrics
		calls  int // For two lookups.
		log    map[string]any
	}{
		"timed": {reply(line(61002, "Dua\r\nbaris"), line(1234, " こんにちは 🫪 "), line(182500, "")),
			&lyrics{"[00:01.234]こんにちは 🫪\n[01:01.002]Dua baris\n[03:02.500]", []timedLine{{1234, "こんにちは 🫪"}, {61002, "Dua baris"}, {182500, ""}}}, 1, map[string]any{"reason": "found"}},
		"decimal time":    {`{"videoId":"dQw4w9WgXcQ","lines":[{"timeMs":1000.0,"text":"x"}]}`, &lyrics{"[00:01.000]x", []timedLine{{1000, "x"}}}, 1, map[string]any{"reason": "found"}},
		"half a unit":     {`{"videoId":"dQw4w9WgXcQ","lines":[{"timeMs":1000.5,"text":"private"}]}`, nil, 2, map[string]any{"reason": "invalid_response"}},
		"empty":           {`{"videoId":"dQw4w9WgXcQ","lines":[],"reason":"untimed"}`, nil, 1, map[string]any{"reason": "empty", "detail": "untimed"}},
		"unknown reason":  {`{"videoId":"dQw4w9WgXcQ","lines":[],"reason":"private"}`, nil, 1, map[string]any{"reason": "empty"}},
		"odd reason":      {`{"videoId":"dQw4w9WgXcQ","lines":[],"reason":5}`, nil, 1, map[string]any{"reason": "empty"}},
		"another video":   {strings.Replace(reply(line(1, "private")), "dQw", "xxx", 1), nil, 2, map[string]any{"reason": "invalid_response"}},
		"no lines":        {`{"videoId":"dQw4w9WgXcQ"}`, nil, 2, map[string]any{"reason": "invalid_response"}},
		"beyond the end":  {reply(line(182501, "private")), nil, 2, map[string]any{"reason": "invalid_response"}},
		"negative time":   {reply(line(-1, "private")), nil, 2, map[string]any{"reason": "invalid_response"}},
		"no time":         {`{"videoId":"dQw4w9WgXcQ","lines":[{"text":"private"}]}`, nil, 2, map[string]any{"reason": "invalid_response"}},
		"no text":         {`{"videoId":"dQw4w9WgXcQ","lines":[{"timeMs":5}]}`, nil, 2, map[string]any{"reason": "invalid_response"}},
		"wrong type":      {reply(line("1", "private")), nil, 2, map[string]any{"reason": "invalid_response"}},
		"only blanks":     {reply(line(1, " ")), nil, 2, map[string]any{"reason": "invalid_response"}},
		"a NUL character": {reply(line(1, "private\x00")), nil, 2, map[string]any{"reason": "invalid_response"}},
		"too long":        {reply(line(1, strings.Repeat("x", 40<<10)), line(2, strings.Repeat("x", 40<<10))), nil, 2, map[string]any{"reason": "invalid_response"}},
		"too many lines":  {reply(slices.Repeat([]map[string]any{line(1, "x")}, 4001)...), nil, 2, map[string]any{"reason": "invalid_response"}},
		"too much output": {strings.Repeat("x", 256<<10+1), nil, 2, map[string]any{"reason": "request_failed"}},
		"not JSON":        {"private", nil, 2, map[string]any{"reason": "invalid_response"}},
	} {
		t.Run(name, func(t *testing.T) {
			log := record(t)
			python := program(t, "python", `[ "$HARAREST_YTMUSIC_COOKIE_PATH" = /jar.txt ] || exit 1`+"\n"+quoted(tt.output))
			source := newYTMusic(Options{Python: python, LyricsScript: "/lyrics.py", Settings: config.YouTube{CookiePath: "/jar.txt"}, Helper: noHelper})
			for range 2 {
				if got := source.lookup(t.Context(), at(t, watch+"&list=x"), 180.5); !same(got, tt.want) {
					t.Fatalf("lookup() = %+v, want %+v", got, tt.want)
				}
			}
			got := calls(t, python)
			if len(got) != tt.calls || !slices.Equal(got[0], []string{"/lyrics.py", "dQw4w9WgXcQ"}) {
				t.Errorf("python got %q, want %d calls", got, tt.calls)
			}
			log.expect(t, "YouTube Music timed lyrics", tt.log)
			log.refuse(t, "private", "こんにちは")
		})
	}
}

var noHelper = homehelper.New(func(string) string { return "" })

func TestYTMusicFromHome(t *testing.T) {
	log := record(t)
	web := &provider{answers: []http.HandlerFunc{status(503), status(404), text(`{"videoId":"dQw4w9WgXcQ","lines":[{"timeMs":1,"text":"x"}]}`)}}
	source := newYTMusic(Options{Python: "/does/not/exist", Helper: home(web.ServeHTTP)})
	for range 2 {
		if got := source.lookup(t.Context(), at(t, watch), 180); got != nil {
			t.Errorf("lookup() = %+v from a helper that failed", got)
		}
	}
	log.expect(t, "YouTube Music timed lyrics", map[string]any{"reason": "request_failed"})
	if got := source.lookup(t.Context(), at(t, watch), 180); got == nil || got.text != "[00:00.001]x" {
		t.Errorf("lookup() = %+v", got)
	}
	if request := web.requests[0]; request.URL.Path != "/lyrics/dQw4w9WgXcQ" || request.Header.Get("Authorization") != "Bearer "+strings.Repeat("x", 43) {
		t.Errorf("asked for %s with %v", request.URL, request.Header)
	}

	for _, tt := range []struct {
		link     string
		duration float64
	}{
		{"https://music.youtube.com/watch", 180}, {"https://music.youtube.com/playlist?v=dQw4w9WgXcQ", 180}, {"https://music.youtube.com/watch?v=short", 180},
		{"https://music.youtube.com/watch?v=dQw4w9WgXc%2F", 180}, {watch, 0}, {watch, 3601},
	} {
		if got := source.lookup(t.Context(), at(t, tt.link), tt.duration); got != nil {
			t.Errorf("lookup(%s, %v) = %+v", tt.link, tt.duration, got)
		}
	}
	if web.count() != 3 {
		t.Errorf("%d requests, want 3", web.count())
	}
}

func TestSourcesBoundTheirQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := record(t)
		slow := func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(time.Second)
			_, _ = io.WriteString(w, `{"candidates":[]}`)
		}
		web := &provider{answers: []http.HandlerFunc{slow}}
		source := newKugou(web.at("lyrics.kugou.com"))
		started := time.Now()
		var asking sync.WaitGroup
		for i := range 17 {
			asking.Go(func() {
				time.Sleep(time.Duration(i) * time.Millisecond)
				// Two songs in a row are the same, so one request serves both.
				source.lookup(t.Context(), song{fmt.Sprint(i / 2), "a", "", 9})
			})
		}
		asking.Wait()
		if took := time.Since(started); web.count() != 8 || took != 8*time.Second {
			t.Errorf("%d requests in %v, want 8 one after another", web.count(), took)
		}
		log.expect(t, "KuGou timed lyrics", map[string]any{"reason": "queue_full"})
		log.expect(t, "KuGou timed lyrics", map[string]any{"reason": "cache_hit", "found": false})
	})
}

func TestKugou(t *testing.T) {
	candidate := func(changes map[string]any) map[string]any {
		fields := map[string]any{"id": "12345", "accesskey": "ABC_def-1", "song": "Lagu KITA", "singer": "Penyanyi", "duration": 181000}
		maps.Copy(fields, changes)
		return fields
	}
	found := func(candidates ...any) string {
		return encoded(map[string]any{"status": 200, "candidates": append([]any{}, candidates...)})
	}
	file := func(lrc string) string {
		return encoded(map[string]any{"status": 200, "content": base64.StdEncoding.EncodeToString([]byte(lrc))})
	}
	good := "\uFEFF[id:$00000000]\r\n[ar:Penyanyi]\r\n[offset:0]\r\n[00:20.5][00:10.00]Chorus <00:10.70>now \r\n\r\n[00:01.234]こんにちは\r\n"
	want := &lyrics{"[00:01.234]こんにちは\n[00:10.000]Chorus now\n[00:20.500]Chorus now", []timedLine{{1234, "こんにちは"}, {10000, "Chorus now"}, {20500, "Chorus now"}}}
	for name, tt := range map[string]struct {
		search, download string
		want             *lyrics
		searches, files  int // For two lookups.
		reason           string
	}{
		"timed":                  {found(candidate(nil)), file(good), want, 1, 1, "found"},
		"a decimal length":       {strings.Replace(found(candidate(nil)), "181000", "181000.0", 1), file(good), want, 1, 1, "found"},
		"nothing":                {found(), "", nil, 1, 0, "empty"},
		"another song":           {found(candidate(map[string]any{"song": "Lagu Lain"})), "", nil, 1, 0, "empty"},
		"another singer":         {found(candidate(map[string]any{"singer": "Orang"})), "", nil, 1, 0, "empty"},
		"another performance":    {found(candidate(map[string]any{"duration": 182501})), "", nil, 1, 0, "empty"},
		"three files at most":    {found(slices.Repeat([]any{candidate(nil)}, 5)...), file("Lagu tanpa waktu"), nil, 1, 3, "empty"},
		"ten candidates at most": {found(append(slices.Repeat([]any{candidate(map[string]any{"song": "Lain"})}, 10), candidate(nil))...), file(good), nil, 1, 0, "empty"},
		"after a broken one":     {found("text", candidate(map[string]any{"id": 5}), candidate(nil)), file(good), want, 1, 1, "found"},
		"only a broken one":      {found(candidate(map[string]any{"accesskey": "../private"})), "", nil, 2, 0, "invalid_response"},
		"one time only":          {found(candidate(nil)), file("[00:01.00]Satu\n[00:01.00]Dua\n[00:05.00]"), nil, 1, 1, "empty"},
		"shifted times":          {found(candidate(nil)), file("[offset:-500]\n" + good[3:]), nil, 2, 2, "invalid_response"},
		"text without time":      {found(candidate(nil)), file("private\n[00:01.00]Satu\n[00:02.00]Dua"), nil, 2, 2, "invalid_response"},
		"odd time":               {found(candidate(nil)), file("[00:01.00]Satu\n[00:02.0000]Dua"), nil, 2, 2, "invalid_response"},
		"invalid second":         {found(candidate(nil)), file("[00:01.00]Satu\n[00:61.00]Dua"), nil, 2, 2, "invalid_response"},
		"beyond the end":         {found(candidate(nil)), file("[00:01.00]Satu\n[03:02.501]Dua"), nil, 2, 2, "invalid_response"},
		"a NUL character":        {found(candidate(nil)), file("[00:01.00]Satu\x00\n[00:02.00]Dua"), nil, 2, 2, "invalid_response"},
		"not UTF-8":              {found(candidate(nil)), file("[00:01.00]Satu\xff\n[00:02.00]Dua"), nil, 2, 2, "invalid_response"},
		"too long":               {found(candidate(nil)), file("[00:01.00]Satu\n[00:02.00]" + strings.Repeat("x", 64<<10)), nil, 2, 2, "invalid_response"},
		"not base64":             {found(candidate(nil)), `{"content":"***"}`, nil, 2, 2, "invalid_response"},
		"folded base64":          {found(candidate(nil)), encoded(map[string]any{"content": "WzAw\nOjAx"}), nil, 2, 2, "invalid_response"},
		"error in the answer":    {`{"status":500,"candidates":[]}`, "", nil, 2, 0, "invalid_response"},
		"no candidates":          {`{"status":200}`, "", nil, 2, 0, "invalid_response"},
		"broken JSON":            {`{"private`, "", nil, 2, 0, "invalid_response"},
		"too large":              {strings.Repeat(" ", 256<<10+1), "", nil, 2, 0, "request_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			log := record(t)
			var searches, files []string
			source := newKugou(fakeweb.Web{"lyrics.kugou.com": func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Accept") != "application/json" || r.Header.Get("User-Agent") != "Hararest/1.0" {
					t.Errorf("asked with %v", r.Header)
				}
				if r.URL.Path == "/search" {
					searches = append(searches, r.URL.String())
					_, _ = io.WriteString(w, tt.search)
					return
				}
				files = append(files, r.URL.String())
				_, _ = io.WriteString(w, tt.download)
			}}.Client())
			for range 2 {
				if got := source.lookup(t.Context(), tune); !same(got, tt.want) {
					t.Fatalf("lookup() = %+v, want %+v", got, tt.want)
				}
			}
			if len(searches) != tt.searches || len(files) != tt.files {
				t.Fatalf("asked for %q and %q, want %d and %d requests", searches, files, tt.searches, tt.files)
			}
			if want := "https://lyrics.kugou.com/search?ver=1&man=yes&client=pc&keyword=Penyanyi+-+Lagu+Kita&duration=180500"; searches[0] != want {
				t.Errorf("searched with %s, want %s", searches[0], want)
			}
			if want := "https://lyrics.kugou.com/download?ver=1&client=pc&id=12345&accesskey=ABC_def-1&fmt=lrc&charset=utf8"; tt.files > 0 && files[0] != want {
				t.Errorf("downloaded %s, want %s", files[0], want)
			}
			if !strings.Contains(log.String(), `"reason":"`+tt.reason+`"`) {
				t.Errorf("logged %s, want %s", log, tt.reason)
			}
			log.refuse(t, "Lagu", "Satu", "private", "kugou.com", "ABC_def")
		})
	}
}

func TestKugouFailures(t *testing.T) {
	log := record(t)
	web := &provider{answers: []http.HandlerFunc{status(500), status(302, "Location", "https://lyrics.kugou.com/other"), nil}}
	source := newKugou(web.at("lyrics.kugou.com"))
	for range 3 {
		if got := source.lookup(t.Context(), tune); got != nil {
			t.Errorf("lookup() = %+v", got)
		}
	}
	if web.count() != 3 {
		t.Errorf("%d requests, want one per lookup", web.count())
	}
	log.expect(t, "KuGou timed lyrics", map[string]any{"reason": "request_failed"})
}
