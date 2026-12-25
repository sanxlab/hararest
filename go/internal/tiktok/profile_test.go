package tiktok

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/limiter"
)

// embed is TikTok's public embed page, which carries about ten recent posts.
func embed(videos ...string) string {
	return `<!DOCTYPE html><script id="__FRONTITY_CONNECT_STATE__" type="application/json">{"source":{"data":{"strategy":{},` +
		`"/embed/@khaby.lame":{"userInfo":{"id":"127905465618821121","uniqueId":"khaby.lame","nickname":"Khabane lame",` +
		`"avatarThumbUrl":"https://p16.example/avatar.jpeg"},"videoList":[` + strings.Join(videos, ",") + `]}}}}</script>`
}

func embedded(id int, more string) string {
	return fmt.Sprintf(`{"id":"%d","desc":"Embed %d","coverUrl":"https://p16.example/%d.jpeg","playCount":%d,"privateItem":false%s}`, id, id, id, 1000+id, more)
}

// printed is count posts from the given id, as yt-dlp prints them.
func printed(from, count int) string {
	var lines strings.Builder
	for id := from; id < from+count; id++ {
		fmt.Fprintf(&lines, `{"id":"%d","title":"Judul terpotong...","description":"Judul lengkap %d","duration":27,"timestamp":1797874809,`+
			`"view_count":5500000,"repost_count":10,"comment_count":20,"uploader":"khaby.lame","uploader_id":"127905465618821121",`+
			`"channel":"Khabane lame","track":"original sound","artists":["Khabane lame"],"thumbnails":[`+
			`{"id":"dynamicCover","url":"https://p16.example/moving.webp"},{"id":"cover","url":"https://p16.example/%d.jpeg"}]}`+"\n", id, id, id)
	}
	return lines.String()
}

// reply is one answer of the embed page: a status, or 200 with a page.
type reply struct {
	status int
	page   string
}

// profile is an account with stand-ins for the embed page and yt-dlp.
type profile struct {
	embeds []reply // One per request; the last one repeats.
	stdout string  // What yt-dlp prints.
	stderr string  // When set, yt-dlp prints this too and fails.

	pages []string   // Embed pages asked for.
	calls [][]string // Arguments of each yt-dlp run.
}

func (p *profile) internet() fakeweb.Web {
	return fakeweb.Web{"www.tiktok.com": func(w http.ResponseWriter, r *http.Request) {
		answer := p.embeds[min(len(p.pages), len(p.embeds)-1)]
		p.pages = append(p.pages, r.URL.String())
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.page)
	}}
}

func (p *profile) get(t *testing.T, query string) (status int, body string) {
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
	if p.stderr != "" {
		exit = 1
	}
	program := write("yt-dlp", fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" '' >>\"$0.calls\"\ncat \"$0.out\"\ncat \"$0.err\" >&2\nexit %d\n", exit))
	write("yt-dlp.out", p.stdout)
	write("yt-dlp.err", p.stderr)
	calls := write("yt-dlp.calls", "")

	status, body = get(t, server(p.internet(), program, limiter.New(1, 0, time.Second)), "/user?"+query)
	noted, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for call := range strings.SplitSeq(strings.TrimSuffix(string(noted), "\n\n"), "\n\n") {
		if call != "" {
			p.calls = append(p.calls, strings.Split(call, "\n"))
		}
	}
	return status, body
}

type page struct {
	Data struct {
		Lists []struct {
			ID, Title, Cover string
			Played           int
			Author           struct{ ID, Username, Nickname, Avatar string }
		}
		NextID string
		Next   bool
	}
}

// parse reads a successful answer and the ids in it.
func parse(t *testing.T, status int, body string) (answer page, ids []string) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), &answer); err != nil || status != 200 {
		t.Fatalf("got %d %s", status, body)
	}
	for _, post := range answer.Data.Lists {
		ids = append(ids, post.ID)
	}
	return answer, ids
}

func account() *profile {
	return &profile{embeds: []reply{{200, embed(embedded(1, ""), embedded(2, ""))}}}
}

const empty = `{"status":"success","data":{"lists":[],"nextId":"","next":false}}`

func TestProfileListsTheLatestPosts(t *testing.T) {
	account := account()
	account.stdout = printed(1, 16)
	status, body := account.get(t, "username=khaby.lame")
	answer, _ := parse(t, status, body)
	if len(answer.Data.Lists) != 15 || !strings.HasSuffix(body, `],"nextId":"15","next":true}}`) {
		t.Errorf("got %d posts and …%s", len(answer.Data.Lists), body[len(body)-60:])
	}
	want := `{"status":"success","data":{"lists":[{"id":"1","region":"","title":"Judul lengkap 1","cover":"https://p16.example/1.jpeg","duration":27,"size":0,` +
		`"video":null,"images":null,"music":"","musicInfo":{"id":"","name":"original sound","cover":"","author":"Khabane lame","duration":0},` +
		`"played":5500000,"comments":20,"share":10,"download":0,"uploaded":1797874809,` +
		`"author":{"id":"127905465618821121","username":"khaby.lame","nickname":"Khabane lame","avatar":"https://p16.example/avatar.jpeg"}},`
	if !strings.HasPrefix(body, want) {
		t.Errorf("got  %s\nwant %s", body, want)
	}
	if want := [][]string{{
		"--ignore-config", "--flat-playlist", "--lazy-playlist", "--playlist-items", "1:16", "--socket-timeout", "8", "--print",
		"%(.{id,title,description,duration,timestamp,view_count,repost_count,comment_count,track,artists,uploader,uploader_id,channel,thumbnails})j",
		"--", "https://www.tiktok.com/@khaby.lame",
	}}; !slices.EqualFunc(account.calls, want, slices.Equal) {
		t.Errorf("yt-dlp got %q, want %q", account.calls, want)
	}
}

func TestProfilePages(t *testing.T) {
	for name, tt := range map[string]struct {
		cursor        string
		first, count  int
		items, nextID string
	}{
		"last page":           {"15", 16, 4, "16:31", ""},
		"past the last post":  {"30", 31, 0, "31:46", ""},
		"full page, no more":  {"0", 1, 15, "1:16", ""},
		"leading zeros":       {"015", 16, 16, "16:31", "30"},
		"up to the limit":     {"135", 136, 16, "136:151", "150"},
		"at the depth limit":  {"150", 151, 16, "151:166", ""},
		"next one is too far": {"140", 141, 16, "141:156", ""},
	} {
		t.Run(name, func(t *testing.T) {
			account := account()
			account.stdout = printed(tt.first, tt.count)
			status, body := account.get(t, "username=khaby.lame&cursor="+tt.cursor)
			answer, ids := parse(t, status, body)
			if len(ids) != min(tt.count, 15) || (len(ids) > 0 && ids[0] != strconv.Itoa(tt.first)) || answer.Data.NextID != tt.nextID || answer.Data.Next != (tt.nextID != "") {
				t.Errorf("got %q, next %q %v", ids, answer.Data.NextID, answer.Data.Next)
			}
			if tt.count == 0 && body != empty {
				t.Errorf("got %s, want %s", body, empty)
			}
			if len(account.calls) != 1 || account.calls[0][4] != tt.items {
				t.Errorf("yt-dlp got %q, want the items %s", account.calls, tt.items)
			}
		})
	}
}

// TikTok answers 400 for "@Khaby.Lame" although the account exists.
func TestProfileNamesIgnoreCaseAndASign(t *testing.T) {
	for _, username := range []string{"@Khaby.Lame", " KHABY.lame\u00a0", "khaby.lame"} {
		account := account()
		account.stdout = printed(1, 1)
		if status, body := account.get(t, "username="+url.QueryEscape(username)); status != 200 {
			t.Fatalf("%q gave %d %s", username, status, body)
		}
		if want := []string{"https://www.tiktok.com/embed/@khaby.lame"}; !slices.Equal(account.pages, want) {
			t.Errorf("%q read %q, want %q", username, account.pages, want)
		}
		if got := account.calls[0]; got[len(got)-1] != "https://www.tiktok.com/@khaby.lame" {
			t.Errorf("%q listed %q", username, got)
		}
	}
}

func TestProfileRefusesInvalidParametersBeforeAnyRequest(t *testing.T) {
	check := func(username, cursor, message string) {
		t.Helper()
		account := account()
		status, body := account.get(t, url.Values{"username": {username}, "cursor": {cursor}}.Encode())
		if want := `{"status":"fail","message":"` + message + `"}`; status != 400 || body != want || account.pages != nil || account.calls != nil {
			t.Errorf("%q %q gave %d %s after %q %q", username, cursor, status, body, account.pages, account.calls)
		}
	}
	for _, username := range []string{"--exec=id", "a b", "../admin", "a/b", "a?b", "kucing🐱", strings.Repeat("a", 25), "@", "@@a", "a\nb"} {
		check(username, "0", "Username TikTok tidak valid.")
	}
	for _, cursor := range []string{"abc", "-1", "+1", "1.5", "1e2", "151", "0015", "1700000000000", " 1"} {
		check("khaby.lame", cursor, "Cursor TikTok tidak valid.")
	}
}

func TestProfileOfAMissingOrEmptyAccount(t *testing.T) {
	for _, status := range []int{400, 404} {
		account := &profile{embeds: []reply{{status, ""}}}
		got, body := account.get(t, "username=tidak.ada")
		if want := `{"status":"fail","message":"Akun TikTok tidak ditemukan atau bersifat privat."}`; got != 404 || body != want || account.calls != nil {
			t.Errorf("an embed page with %d gave %d %s and started %q", status, got, body, account.calls)
		}
	}
	account := &profile{embeds: []reply{{200, embed()}}}
	if status, body := account.get(t, "username=khaby.lame"); status != 200 || body != empty || account.calls != nil {
		t.Errorf("an account without posts gave %d %s and started %q", status, body, account.calls)
	}
}

const (
	refused = "ERROR: [tiktok:user] khaby.lame: HTTP Error 403: Forbidden"
	failed  = `{"status":"error","message":"Daftar video TikTok sedang tidak bisa diambil. Coba lagi nanti."}`
)

func TestProfileFallsBackToTheEmbedPage(t *testing.T) {
	account := &profile{stderr: refused, embeds: []reply{{200, embed(
		embedded(1, ""), "null", `"text"`, `{"id":5}`, embedded(2, `,"privateItem":true`), embedded(3, `,"privateItem":"true"`), `{"id":"4","desc":5,"playCount":"6"}`,
	)}}}
	status, body := account.get(t, "username=khaby.lame")
	answer, ids := parse(t, status, body)
	if !slices.Equal(ids, []string{"1", "3", "4"}) || answer.Data.NextID != "" || answer.Data.Next {
		t.Errorf("got %q, next %q %v", ids, answer.Data.NextID, answer.Data.Next)
	}
	want := `{"id":"1","region":"","title":"Embed 1","cover":"https://p16.example/1.jpeg","duration":0,"size":0,"video":null,"images":null,"music":"",` +
		`"musicInfo":{"id":"","name":"","cover":"","author":"","duration":0},"played":1001,"comments":0,"share":0,"download":0,"uploaded":0,` +
		`"author":{"id":"127905465618821121","username":"khaby.lame","nickname":"Khabane lame","avatar":"https://p16.example/avatar.jpeg"}}`
	if !strings.Contains(body, want) || !strings.Contains(body, `{"id":"4","region":"","title":"","cover":"",`) {
		t.Errorf("got  %s\nwant %s", body, want)
	}

	// The embed page only knows the first page.
	if status, body := account.get(t, "username=khaby.lame&cursor=15"); status != 503 || body != failed {
		t.Errorf("a later page gave %d %s", status, body)
	}
	// An account that yt-dlp finds empty is not a failure, but the embed page knows better.
	account.stderr = ""
	if status, body := account.get(t, "username=khaby.lame"); status != 200 || !strings.Contains(body, `"title":"Embed 1"`) {
		t.Errorf("an empty listing gave %d %s", status, body)
	}
}

func TestProfileKeepsWhatYtDlpListedBeforeItFailed(t *testing.T) {
	account := account()
	account.stdout, account.stderr = printed(16, 6)+`{"id": "22", "tit`, refused
	status, body := account.get(t, "username=khaby.lame&cursor=15")
	if answer, ids := parse(t, status, body); len(ids) != 6 || answer.Data.NextID != "21" || !answer.Data.Next {
		t.Errorf("got %q, next %q %v", ids, answer.Data.NextID, answer.Data.Next)
	}
}

func TestProfileIgnoresBrokenEntries(t *testing.T) {
	account := account()
	account.stdout = "\n" + strings.Join([]string{
		`null`, `[1]`, `{"id":1}`, `{"id":"5abc"}`, `{"id":"abc5"}`, `{"id":"1`,
		`{"id":"7","title":"Judul","description":"","duration":10.5,"view_count":null,"comment_count":"3","artists":["A",null,5,"B"],"thumbnails":[{"url":"first.jpg"},null]}`,
		`{"id":"8","title":5,"duration":-0.5,"artists":"A","thumbnails":{"id":"cover"}}`,
	}, "\r\n")
	status, body := account.get(t, "username=khaby.lame")
	const author = `"author":{"id":"","username":"khaby.lame","nickname":"","avatar":"https://p16.example/avatar.jpeg"}}`
	want := `{"status":"success","data":{"lists":[` +
		`{"id":"7","region":"","title":"Judul","cover":"first.jpg","duration":11,"size":0,"video":null,"images":null,"music":"",` +
		`"musicInfo":{"id":"","name":"","cover":"","author":"A, B","duration":0},"played":0,"comments":0,"share":0,"download":0,"uploaded":0,` + author +
		`,{"id":"8","region":"","title":"","cover":"","duration":0,"size":0,"video":null,"images":null,"music":"",` +
		`"musicInfo":{"id":"","name":"","cover":"","author":"","duration":0},"played":0,"comments":0,"share":0,"download":0,"uploaded":0,` + author +
		`],"nextId":"","next":false}}`
	if status != 200 || body != want {
		t.Errorf("got  %d %s\nwant     %s", status, body, want)
	}
}

func TestProfileWithoutAReadableEmbedPage(t *testing.T) {
	const state = `<script id="__FRONTITY_CONNECT_STATE__">`
	for name, answer := range map[string]reply{
		"refused":        {403, ""},
		"challenge page": {200, "<html>_wafchallengeid</html>"},
		"broken data":    {200, state + "{oops</script>"},
		"no data":        {200, state + "</script>"},
		"null":           {200, state + "null</script>"},
		"no page":        {200, state + `{"source":{"data":{"a":null,"b":{"videoList":"x"}}}}</script>`},
	} {
		t.Run(name, func(t *testing.T) {
			account := &profile{embeds: []reply{answer}, stdout: printed(1, 3)}
			status, body := account.get(t, "username=khaby.lame")
			if answer, ids := parse(t, status, body); len(ids) != 3 || answer.Data.Lists[0].Author.Avatar != "" {
				t.Errorf("got %s", body)
			}
			if len(account.pages) != 1 {
				t.Errorf("read the embed page %d times although yt-dlp listed the posts", len(account.pages))
			}
			account.stdout, account.stderr = "", refused
			if status, body := account.get(t, "username=khaby.lame"); status != 503 || body != failed {
				t.Errorf("got %d %s, want %s", status, body, failed)
			}
		})
	}
}

// From Heroku, about three in ten reads of the embed page fail, and asking again helps.
func TestProfileReadsTheEmbedPageAgain(t *testing.T) {
	for _, query := range []string{"username=tidak.ada", "username=tidak.ada&cursor=15"} {
		account := &profile{stderr: refused, embeds: []reply{{429, ""}, {400, ""}}}
		if status, body := account.get(t, query); status != 404 || !strings.Contains(body, "Akun TikTok tidak ditemukan atau bersifat privat.") {
			t.Errorf("%s gave %d %s", query, status, body)
		}
	}
	account := account()
	account.stderr = refused
	account.embeds = append([]reply{{429, ""}}, account.embeds...)
	status, body := account.get(t, "username=khaby.lame")
	if _, ids := parse(t, status, body); !slices.Equal(ids, []string{"1", "2"}) || len(account.pages) != 2 {
		t.Errorf("got %q after reading %q", ids, account.pages)
	}
}

// The reason is the only way to tell a blocked address from a broken install.
func TestProfileLogsWhyYtDlpFailed(t *testing.T) {
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))

	account := account()
	account.stderr = "WARNING: x\n" + strings.Repeat("é", 400) + "\n"
	account.get(t, "username=khaby.lame")
	if want := `msg="yt-dlp could not list a TikTok account" listed=0 timedOut=false detail=` + strings.Repeat("é", 300) + "\n"; !strings.Contains(log.String(), want) {
		t.Errorf("logged %s\nwant %s", &log, want)
	}
	log.Reset()
	get(t, server(account.internet(), "/does/not/exist", limiter.New(1, 0, time.Second)), "/user?username=khaby.lame")
	if !strings.Contains(log.String(), "/does/not/exist: no such file or directory") {
		t.Errorf("logged %s", &log)
	}
}

// Heroku cuts a request off after 30 seconds, so nothing here may take long.
func TestProfileHasTimeForEveryStep(t *testing.T) {
	if total := 2*embedTimeout + queueWait + listTimeout; total > 28*time.Second {
		t.Errorf("a profile may take %v", total)
	}
	synctest.Test(t, func(t *testing.T) {
		processes := limiter.New(1, 5, time.Minute)
		free := make(chan struct{})
		go func() { _ = processes.Do(t.Context(), func() error { <-free; return nil }) }()
		synctest.Wait()

		started := time.Now()
		account := account()
		handler := server(account.internet(), "/does/not/exist", processes)
		status, body := get(t, handler, "/user?username=khaby.lame")
		if _, ids := parse(t, status, body); !slices.Equal(ids, []string{"1", "2"}) || time.Since(started) != 5*time.Second {
			t.Errorf("got %q after %v", ids, time.Since(started))
		}
		if status, body := get(t, handler, "/user?username=khaby.lame&cursor=15"); status != 503 || !strings.Contains(body, "Coba lagi sebentar lagi.") {
			t.Errorf("a later page gave %d %s", status, body)
		}
		close(free)
	})
	synctest.Test(t, func(t *testing.T) {
		silent := fakeweb.Web{"www.tiktok.com": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }}
		started := time.Now()
		if status, body := get(t, server(silent, "/does/not/exist", limiter.New(1, 0, time.Second)), "/user?username=khaby.lame"); status != 503 || body != failed {
			t.Errorf("got %d %s", status, body)
		}
		if waited := time.Since(started); waited != 2*embedTimeout {
			t.Errorf("waited %v for the embed page", waited)
		}
	})
}
