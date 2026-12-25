package pixiv

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// get sends one request to a server that sees only internet.
func get(internet fakeweb.Web, target string) *httptest.ResponseRecorder {
	server := web.NewServer(web.Group{Prefix: "/api/pixiv", Use: []web.Middleware{web.ValidateQuery}, Routes: New(internet.Client()).Routes()})
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, httptest.NewRequest("GET", "/api/pixiv"+target, nil))
	return recorder
}

// pixiv answers each path of the web API with the given JSON and any other
// path with 404. A body that starts with a digit is a status.
func pixiv(answers map[string]string) fakeweb.Web {
	return fakeweb.Web{"www.pixiv.net": func(w http.ResponseWriter, r *http.Request) {
		answer, known := answers[strings.TrimPrefix(r.URL.RequestURI(), "/ajax")]
		switch {
		case !known:
			w.WriteHeader(404)
		case answer == "500":
			w.WriteHeader(500)
		default:
			_, _ = io.WriteString(w, answer)
		}
	}}
}

func check(t *testing.T, response *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if response.Code != status || response.Body.String() != body {
		t.Errorf("got  %d %.600s\nwant %d %s", response.Code, response.Body, status, body)
	}
}

func failure(status int, message string) string {
	word := "fail"
	if status >= 500 {
		word = "error"
	}
	return `{"status":"` + word + `","message":"` + message + `"}`
}

const (
	noArtwork = "Pixiv could not retrieve the requested artwork."
	noSearch  = "Pixiv search is currently unavailable."
	noUser    = "Pixiv user information is currently unavailable."
)

func TestArtwork(t *testing.T) {
	asked := []string{}
	response := get(fakeweb.Web{"www.pixiv.net": func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.String())
		for name, want := range map[string]string{
			"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36", "Accept-Language": "en-US,en;q=0.9",
			"Referer": "https://www.pixiv.net/", "Accept": "application/json, text/plain, */*",
		} {
			if got := r.Header.Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		if strings.HasSuffix(r.URL.Path, "/pages") {
			_, _ = io.WriteString(w, `{"error":false,"body":[{"urls":{"original":"https:\/\/i.pximg.net\/1_p0.jpg"}},{"urls":{}},{"urls":{"original":"https://i.pximg.net/1_p1.jpg"}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"error":false,"body":{"id":"456","title":"A <b>","description":"Text","userName":"Artist","xRestrict":1,`+
			`"tags":{"tags":[{"tag":"R-18"},{"tag":""},null,{"tag":"original"}]},"urls":{"original":"https://i.pximg.net/other.jpg"}}}`)
	}}, "?id=456")
	check(t, response, 200, `{"success":true,"data":{"id":"456","title":"A <b>","description":"Text","author":"Artist",`+
		`"urls":["https://i.pximg.net/1_p0.jpg","https://i.pximg.net/1_p1.jpg"],"nsfw":true,"xRestrict":1,"tags":["R-18","original"]}}`)
	if want := []string{"https://www.pixiv.net/ajax/illust/456", "https://www.pixiv.net/ajax/illust/456/pages"}; !slices.Equal(asked, want) {
		t.Errorf("asked for %v, want %v", asked, want)
	}
}

func TestArtworkIdentifiers(t *testing.T) {
	internet := pixiv(map[string]string{"/illust/123": `{"body":{"id":"123","urls":{"original":"x"}}}`})
	for _, id := range []string{
		"123", " 123 ", "https://www.pixiv.net/artworks/123", "http://pixiv.net/en/artworks/123/", "https://touch.pixiv.net:443/artworks/123?x=1#2",
		"https://WWW.PIXIV.NET/artworks/123", "https://www.pixiv.net/member_illust.php?mode=medium&illust_id=123&other=456",
	} {
		for _, name := range []string{"id", "url"} {
			check(t, get(internet, "?"+name+"="+url.QueryEscape(id)), 200, `{"success":true,"data":{"id":"123","description":"","urls":["x"],"nsfw":false,"xRestrict":0,"tags":[]}}`)
		}
	}
	for _, id := range []string{
		"garbage123", "0", "0123", "-1", "1.5", "https://evil.example/12345678", "https://pixiv.net/users/12345678", "https://pixiv.net.evil.example/artworks/123",
		"https://notpixiv.net/artworks/123", "ftp://pixiv.net/artworks/123", "https://user@pixiv.net/artworks/123", "https://:pass@pixiv.net/artworks/123",
		"https://pixiv.net:8443/artworks/123", "https://pixiv.net/artworks/0123", "https://pixiv.net/eng/artworks/123", "https://pixiv.net/artworks/123/x",
		"https://pixiv.net/member_illust.php?illust_id=0", "https://pixiv.net/other.php?illust_id=123", "www.pixiv.net/artworks/123", "https://pixiv.net/%61rtworks/123",
	} {
		check(t, get(nil, "?id="+url.QueryEscape(id)), 400, failure(400, "Invalid Pixiv ID or artwork URL"))
	}
	check(t, get(nil, ""), 400, failure(400, "Pixiv ID or URL (id / url) is required"))
	check(t, get(nil, "?id="), 400, failure(400, `Parameter \"id\" must be a non-empty string.`))
}

// Pixiv hides the addresses of R-18 works from visitors who are not signed in.
func TestArtworkFallbacks(t *testing.T) {
	const (
		square = `"userIllusts":{"9":null,"123":{"url":"https://i.pximg.net/c/250x250_80_a2/img-master/img/2026/09/21/00/00/00/123_p0_square1200.jpg"}}`
		plain  = `{"body":{"id":"123","title":"","urls":{"original":"https://i.pximg.net/own.png"}}}`
		own    = `"urls":["https://i.pximg.net/own.png"]`
	)
	original := func(page string) string {
		return "https://i.pximg.net/img-original/img/2026/09/21/00/00/00/123_p" + page
	}
	for name, tt := range map[string]struct {
		artwork, pages string
		extension      string // The one that exists.
		want           string // Part of a good answer, or the message of a failure.
		probes         int
	}{
		"no pages":                 {plain, "404", "", own, 0},
		"pages refused":            {plain, `{"error":true,"body":[{"urls":{"original":"x"}}]}`, "", own, 0},
		"pages without a body":     {plain, `{"body":null}`, "", own, 0},
		"pages are HTML":           {plain, `<html>`, "", own, 0},
		"no list of pages":         {plain, `{"error":true,"body":{}}`, "", "Invalid Pixiv page data", 0},
		"too many pages":           {plain, `{"body":[` + strings.Repeat("{},", 1000) + `{}]}`, "", "Invalid Pixiv page data", 0},
		"hidden pages":             {plain, `{"body":[{"urls":{"original":null}}]}`, "", noArtwork, 0},
		"only a small picture":     {`{"body":{"id":"123","urls":{"original":null},` + square + `}}`, "404", ".jpg", `"urls":["` + original("0.jpg") + `"]`, 1},
		"small picture, two pages": {`{"body":{"pageCount":2,` + square + `}}`, "404", ".gif", `"urls":["` + original("0.gif") + `","` + original("1.gif") + `"]`, 3},
		"small picture, no page":   {`{"body":{"pageCount":null,` + square + `}}`, "404", "", "Original Pixiv media is unavailable.", 3},
		"other small picture":      {`{"body":{"userIllusts":{"123":{"url":"https://i.pximg.net/123.jpg"}}}}`, "404", ".jpg", noArtwork, 0},
		"no small picture":         {`{"body":{"userIllusts":[]}}`, "404", ".jpg", noArtwork, 0},
		"count beyond reason":      {`{"body":{"pageCount":1e12,` + square + `}}`, "404", ".jpg", "Invalid Pixiv page count", 0},
		"one page too many":        {`{"body":{"pageCount":1001,` + square + `}}`, "404", ".jpg", "Invalid Pixiv page count", 0},
		"count as text":            {`{"body":{"pageCount":"2",` + square + `}}`, "404", ".jpg", "Invalid Pixiv page count", 0},
		"half a page":              {`{"body":{"pageCount":1.5,` + square + `}}`, "404", ".jpg", "Invalid Pixiv page count", 0},
		"negative count":           {`{"body":{"pageCount":-1,` + square + `}}`, "404", ".jpg", "Invalid Pixiv page count", 0},
	} {
		t.Run(name, func(t *testing.T) {
			answers := map[string]string{"/illust/123": tt.artwork}
			if tt.pages != "404" {
				answers["/illust/123/pages"] = tt.pages
			}
			internet, probes := pixiv(answers), 0
			internet["i.pximg.net"] = func(w http.ResponseWriter, r *http.Request) {
				probes++
				if r.Method != "HEAD" || r.Header.Get("Referer") != "https://www.pixiv.net/" {
					t.Errorf("probe = %s %v", r.Method, r.Header)
				}
				if r.URL.String() != original("0"+tt.extension) {
					w.WriteHeader(404)
				}
				w.Header().Set("Content-Length", "20000000") // The size of the picture is no obstacle.
			}
			response := get(internet, "?id=123")
			if strings.HasPrefix(tt.want, `"urls"`) {
				if response.Code != 200 || !strings.Contains(response.Body.String(), tt.want) {
					t.Errorf("got %d %s, want %s", response.Code, response.Body, tt.want)
				}
			} else if tt.want == "Original Pixiv media is unavailable." {
				check(t, response, 404, failure(404, tt.want))
			} else {
				check(t, response, 503, failure(503, tt.want))
			}
			if probes != tt.probes {
				t.Errorf("probed %d addresses, want %d", probes, tt.probes)
			}
		})
	}
}

func TestArtworkFailures(t *testing.T) {
	const invalid = "Invalid Pixiv response"
	for answer, message := range map[string]string{
		"500": noArtwork,
		`{"error":true,"message":"secret detail","body":[]}`: noArtwork,
		`{"error":false,"body":[]}`:                          noArtwork,
		`{"error":false,"body":"text"}`:                      invalid,
		`{"error":false}`:                                    invalid,
		`null`:                                               invalid,
		`<html>`:                                             invalid,
		``:                                                   invalid,
	} {
		t.Run(answer, func(t *testing.T) {
			check(t, get(pixiv(map[string]string{"/illust/123": answer}), "?id=123"), 503, failure(503, message))
		})
	}
	check(t, get(nil, "?id=123"), 503, failure(503, noArtwork))
}

func TestArtworkKeepsOddFields(t *testing.T) {
	for body, want := range map[string]string{
		`{"id":null,"title":null,"userName":null,"description":null}`: `{"id":null,"title":null,"description":"","author":null,`,
		`{"id":7,"title":5,"xRestrict":"1"}`:                          `{"id":7,"title":5,"description":"",`,
		`{"title":"<\/b> & \u00e9"}`:                                  `{"title":"</b> & é","description":"",`,
	} {
		response := get(pixiv(map[string]string{"/illust/1": `{"body":` + body + `}`, "/illust/1/pages": `{"body":[{"urls":{"original":"x"}}]}`}), "?id=1")
		check(t, response, 200, `{"success":true,"data":`+want+`"urls":["x"],"nsfw":false,"xRestrict":0,"tags":[]}}`)
	}
}

func TestSearch(t *testing.T) {
	for query, want := range map[string]string{
		"?q=kucing":                      "/ajax/search/artworks/kucing?word=kucing&order=date_d&mode=all&p=1&s_mode=s_tag_full",
		"?q=a/b+%E7%8C%AB'&mode=safe":    "/ajax/search/artworks/a%2Fb%20%E7%8C%AB'?word=a%2Fb%20%E7%8C%AB%27&order=date_d&mode=safe&p=1&s_mode=s_tag_full",
		"?q=x&mode=other":                "/ajax/search/artworks/x?word=x&order=date_d&mode=all&p=1&s_mode=s_tag_full",
		"?q=x&mode=r18":                  "/ajax/search/artworks/x?word=x&order=date_d&mode=r18&p=1&s_mode=s_tag_full",
		"?q=x&mode=safe&nsfw=true":       "/ajax/search/artworks/x?word=x&order=date_d&mode=r18&p=1&s_mode=s_tag_full",
		"?q=x&mode=safe&nsfw=1":          "/ajax/search/artworks/x?word=x&order=date_d&mode=r18&p=1&s_mode=s_tag_full",
		"?q=x&mode=safe&nsfw=yes&page=2": "/ajax/search/artworks/x?word=x&order=date_d&mode=safe&p=1&s_mode=s_tag_full",
	} {
		response := get(fakeweb.Web{"www.pixiv.net": func(w http.ResponseWriter, r *http.Request) {
			if got := r.URL.RequestURI(); got != want {
				t.Errorf("%s asked for %s, want %s", query, got, want)
			}
			_, _ = io.WriteString(w, `{"error":false,"body":{"illustManga":{"data":[{"isAdContainer":true},`+
				`{"id":"1","title":"Satu","url":"https:\/\/i.pximg.net\/1.jpg","userName":"A","xRestrict":0,"tags":["kucing"]},`+
				`{"id":"2","title":"Dua","url":"2.jpg","userName":"B","tags":["r18"]},{"id":3,"title":"Tiga","url":"3.jpg","userName":"C","xRestrict":2},`+
				`{"id":"4","title":"","url":"4.jpg","userName":"D"},{"id":"5","title":"Lima","url":"","userName":"D"},{"id":"6","title":"Enam","url":"6.jpg"}]}}}`)
		}}, "/search"+query)
		check(t, response, 200, `{"success":true,"data":{"results":[{"id":"1","title":"Satu","url":"https://i.pximg.net/1.jpg","author":"A","nsfw":false,"xRestrict":0,"tags":["kucing"]},`+
			`{"id":"2","title":"Dua","url":"2.jpg","author":"B","nsfw":true,"xRestrict":0,"tags":["r18"]},{"id":3,"title":"Tiga","url":"3.jpg","author":"C","nsfw":true,"xRestrict":2,"tags":[]}]}}`)
	}
	check(t, get(nil, "/search"), 400, failure(400, "Search query (q) is required"))
	check(t, get(nil, "/search?q=%20"), 400, failure(400, `Parameter \"q\" must be a non-empty string.`))
}

func TestSearchAnswers(t *testing.T) {
	const address = "/search/artworks/x?word=x&order=date_d&mode=all&p=1&s_mode=s_tag_full"
	many := strings.TrimSuffix(strings.Repeat(`{"id":"1","title":"T","url":"u","userName":"A"},`, 12), ",")
	response := get(pixiv(map[string]string{address: `{"body":{"illustManga":{"data":[` + many + `]}}}`}), "/search?q=x")
	if count := strings.Count(response.Body.String(), `"id":"1"`); response.Code != 200 || count != 10 {
		t.Errorf("got %d with %d results, want 10", response.Code, count)
	}
	for _, answer := range []string{`{"body":{"illustManga":{"data":[]}}}`, `{"body":[]}`, `{}`, `null`, `<html>`, ``} {
		check(t, get(pixiv(map[string]string{address: answer}), "/search?q=x"), 200, `{"success":true,"data":{"results":[]}}`)
	}
	for _, answer := range []string{"500", `{"error":true,"message":"Authorization=private-token /private/config","body":[]}`} {
		check(t, get(pixiv(map[string]string{address: answer}), "/search?q=x"), 503, failure(503, noSearch))
	}
	check(t, get(nil, "/search?q=x"), 503, failure(503, noSearch))
}

func TestUser(t *testing.T) {
	works := `{"1001":{"id":"1001","title":"Safe","url":"https:\/\/i.pximg.net\/1.jpg","xRestrict":0,"tags":["safe"],"pageCount":3,"width":10,"height":20},` +
		`"10020":{"id":"10020","url":"2.jpg","xRestrict":1},"99":{"id":99,"title":"Old","url":"3.jpg","tags":["R18"],"pageCount":"2"},"5":{"id":"5"},"6":null}`
	internet := pixiv(map[string]string{
		"/user/789?full=1": `{"error":false,"body":{"userId":"789","name":"Artist","comment":"Hi","image":"small.jpg","imageBig":"big.jpg","premium":true,` +
			`"social":{"twitter":{"url":"https://twitter.com/artist"}}}}`,
		"/user/789/profile/top?lang=en": `{"error":false,"body":{"illusts":` + works + `,"manga":{"500":{"id":"500","title":"Manga","url":"4.jpg"}},"novels":[]}}`,
	})
	const (
		newest = `{"id":"10020","title":"","url":"2.jpg","nsfw":true,"xRestrict":1,"tags":[],"pageCount":1}`
		safe   = `{"id":"1001","title":"Safe","url":"https://i.pximg.net/1.jpg","nsfw":false,"xRestrict":0,"tags":["safe"],"pageCount":3,"width":10,"height":20}`
		manga  = `{"id":"500","title":"Manga","url":"4.jpg","nsfw":false,"xRestrict":0,"tags":[],"pageCount":1}`
		old    = `{"id":"99","title":"Old","url":"3.jpg","nsfw":true,"xRestrict":0,"tags":["R18"],"pageCount":1}`
	)
	for query, works := range map[string][]string{
		"":                     {newest, safe, manga, old},
		"&mode=all":            {newest, safe, manga, old},
		"&mode=other":          {newest, safe, manga, old},
		"&mode=safe":           {safe, manga},
		"&mode=r18":            {newest, old},
		"&nsfw=true":           {newest, old},
		"&nsfw=1":              {newest, old},
		"&nsfw=false":          {safe, manga},
		"&nsfw=maybe":          {safe, manga},
		"&nsfw=true&mode=all":  {newest, old},
		"&nsfw=true&mode=safe": {},
	} {
		check(t, get(internet, "/user?id=789"+query), 200, `{"success":true,"data":{"user":{"id":"789","name":"Artist","comment":"Hi","avatar":"big.jpg",`+
			`"premium":true,"twitterUrl":"https://twitter.com/artist"},"artworks":[`+strings.Join(works, ",")+`]}}`)
	}
}

func TestUserWithLittleInformation(t *testing.T) {
	const profile = "/user/7?full=1"
	for top, internet := range map[string]fakeweb.Web{
		"missing": pixiv(map[string]string{profile: `{"body":{"image":"small.jpg","comment":"","social":[]}}`}),
		"refused": pixiv(map[string]string{profile: `{"body":{"image":"small.jpg"}}`, "/user/7/profile/top?lang=en": `{"error":true,"body":{"illusts":{"1":{"id":"1","url":"x"}}}}`}),
		"empty":   pixiv(map[string]string{profile: `{"body":{"image":"small.jpg"}}`, "/user/7/profile/top?lang=en": `{"body":{"illusts":[],"manga":[]}}`}),
		"HTML":    pixiv(map[string]string{profile: `{"body":{"image":"small.jpg"}}`, "/user/7/profile/top?lang=en": `<html>`}),
	} {
		t.Run(top, func(t *testing.T) {
			check(t, get(internet, "/user?id=7"), 200, `{"success":true,"data":{"user":{"id":"7","name":"","avatar":"small.jpg","premium":false},"artworks":[]}}`)
		})
	}
	works := []string{}
	for i := range 20 {
		id := string(rune('a'+i%2)) + strings.Repeat("0", i)
		works = append(works, `"1`+id[1:]+`":{"id":"1`+id[1:]+`","url":"x"}`)
	}
	response := get(pixiv(map[string]string{profile: `{"body":{}}`, "/user/7/profile/top?lang=en": `{"body":{"illusts":{` + strings.Join(works, ",") + `}}}`}), "/user?id=7")
	if count := strings.Count(response.Body.String(), `"url":"x"`); count != 15 {
		t.Errorf("got %d artworks, want 15: %s", count, response.Body)
	}
}

func TestUserIdentifiers(t *testing.T) {
	internet := pixiv(map[string]string{"/user/789?full=1": `{"body":{"userId":"789","name":"Artist"}}`})
	for _, id := range []string{
		"789", " 789 ", "https://www.pixiv.net/users/789", "http://www.pixiv.net/en/users/789/", "pixiv.net/users/789", "www.pixiv.net/member.php?id=789",
		"https://www.pixiv.net/member_illust.php?id=789&type=all",
	} {
		for _, name := range []string{"id", "url", "userId", "user"} {
			check(t, get(internet, "/user?"+name+"="+url.QueryEscape(id)), 200, `{"success":true,"data":{"user":{"id":"789","name":"Artist","premium":false},"artworks":[]}}`)
		}
	}
	for _, id := range []string{
		"artist", "0", "https://pixiv.net/artworks/789", "https://evil.example/users/789", "evil.example/users/789", "https://user@pixiv.net/users/789",
		"https://pixiv.net:81/users/789", "HTTPS://pixiv.net/users/789", "ftp://pixiv.net/users/789", "https://pixiv.net/other.php?id=789", "https://pixiv.net/users/789/artworks",
	} {
		check(t, get(nil, "/user?id="+url.QueryEscape(id)), 400, failure(400, "Invalid Pixiv user ID or profile URL"))
	}
	check(t, get(nil, "/user"), 400, failure(400, "Pixiv user ID or URL (id / url) is required"))
}

func TestUserFailures(t *testing.T) {
	const invalid = "Invalid Pixiv user response"
	for answer, message := range map[string]string{
		"500": noUser,
		`{"error":true,"message":"private-token","body":[]}`: noUser,
		`{"body":null}`: invalid,
		`{"body":true}`: invalid,
		`<html>`:        invalid,
	} {
		check(t, get(pixiv(map[string]string{"/user/7?full=1": answer}), "/user?id=7"), 503, failure(503, message))
	}
	check(t, get(nil, "/user?id=7"), 503, failure(503, noUser))
}
