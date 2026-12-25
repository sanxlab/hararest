package wikipedia

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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
	server := web.NewServer(web.Group{Prefix: "/api/wikipedia", Use: []web.Middleware{web.ValidateQuery}, Routes: New(internet.Client()).Routes()})
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, httptest.NewRequest("GET", "/api/wikipedia"+target, nil))
	return recorder
}

func scrape(internet fakeweb.Web, address string) *httptest.ResponseRecorder {
	return get(internet, "/scrape?url="+url.QueryEscape(address))
}

func says(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// want checks a failure and its message.
func want(t *testing.T, response *httptest.ResponseRecorder, status int, message string) {
	t.Helper()
	word := "fail"
	if status >= 500 {
		word = "error"
	}
	if body := `{"status":"` + word + `","message":"` + message + `"}`; response.Code != status || response.Body.String() != body {
		t.Errorf("got %d %.300s, want %d %s", response.Code, response.Body, status, body)
	}
}

const wiki = `<!doctype html><html lang="en"><head>
  <link rel="canonical" href="https://en.wikipedia.org/wiki/Wiki">
</head><body><h1 id="firstHeading"><span class="mw-parser-output">Wiki</span></h1>
<div id="mw-content-text"><div class="mw-parser-output">
  <div class="hatnote">Not article content</div>
  <table class="infobox"><tr><td>Sidebar<img src="//upload.wikimedia.org/wiki.png" alt="Wiki image"></td></tr></table>
  <p>A <b>wiki</b> is editable.<sup class="reference">[1]</sup></p><p>Second paragraph.</p>
  <div class="mw-heading"><h2 id="History">History</h2><span class="mw-editsection">[edit]</span></div>
  <p>First wiki.</p><h3><span id="Editing" class="mw-headline">Editing</span></h3>
  <ul><li>One</li><li>Two<p>Nested text.</p></li></ul>
  <div class="reflist">Citation noise</div><div class="navbox">Navigation noise</div>
</div></div><div id="mw-normal-catlinks"><ul><li><a>Wikis</a></li></ul></div></body></html>`

func TestScrape(t *testing.T) {
	response := scrape(fakeweb.Web{"en.wikipedia.org": func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Scheme != "https" || r.URL.Path != "/wiki/Wiki" || r.Header.Get("Accept") != "text/html" ||
			r.Header.Get("User-Agent") != "Hararest/1.0 (Wikipedia article scraper)" {
			t.Errorf("request = %s %v", r.URL, r.Header)
		}
		_, _ = io.WriteString(w, wiki)
	}}, "https://en.wikipedia.org/wiki/Wiki")
	want := `{"status":"success","data":{"source_url":"https://en.wikipedia.org/wiki/Wiki","title":"Wiki","language":"en",` +
		`"summary":"A wiki is editable.\n\nSecond paragraph.",` +
		`"content":"A wiki is editable.\n\nSecond paragraph.\n\nHistory\n\nFirst wiki.\n\nEditing\n\nOne Two Nested text.",` +
		`"sections":[{"title":"History","level":2,"id":"History","content":"First wiki."},{"title":"Editing","level":3,"id":"Editing","content":"One Two Nested text."}],` +
		`"images":[{"url":"https://upload.wikimedia.org/wiki.png","alt":"Wiki image"}],"categories":["Wikis"]}}`
	if response.Code != 200 || response.Body.String() != want {
		t.Errorf("got %d %s\nwant %s", response.Code, response.Body, want)
	}
}

func TestScrapeRefusesOtherAddresses(t *testing.T) {
	const (
		notAllowed = "Only Wikipedia article URLs are allowed."
		plain      = "Invalid Wikipedia URL protocol, credentials, or port."
		format     = "URL must use the Wikipedia /wiki/Article format."
		badTitle   = "Invalid Wikipedia article title."
	)
	for address, failure := range map[string]struct {
		status  int
		message string
	}{
		"":                              {400, `Parameter \"url\" must be a non-empty string.`},
		"not-a-url":                     {400, "Invalid Wikipedia URL."},
		"en.wikipedia.org/wiki/Wiki":    {400, "Invalid Wikipedia URL."},
		"//en.wikipedia.org/wiki/Wiki":  {400, "Invalid Wikipedia URL."},
		"https://example.com/wiki/Wiki": {403, notAllowed},
		"https://en.wikipedia.org.evil.com/wiki/":      {403, notAllowed},
		"https://wikipedia.org/wiki/Wiki":              {403, notAllowed},
		"https://a.en.wikipedia.org/wiki/Wiki":         {403, notAllowed},
		"javascript:alert(1)":                          {403, notAllowed},
		"ftp://en.wikipedia.org/wiki/Wiki":             {400, plain},
		"https://user:pass@en.wikipedia.org/wiki/Wiki": {400, plain},
		"https://:pass@en.wikipedia.org/wiki/Wiki":     {400, plain},
		"https://en.wikipedia.org:8443/wiki/Wiki":      {400, plain},
		"http://en.wikipedia.org:443/wiki/Wiki":        {400, plain},
		"https://en.wikipedia.org/w/index.php":         {400, format},
		"https://en.wikipedia.org":                     {400, format},
		"https://en.wikipedia.org/wiki/":               {400, format},
		"https://en.wikipedia.org/wiki/%20":            {400, format},
		"https://en.wikipedia.org/wiki/..":             {400, format},
		"https://en.wikipedia.org/wiki/%ZZ":            {400, badTitle},
		"https://en.wikipedia.org/wiki/%FF":            {400, badTitle},
	} {
		t.Run(address, func(t *testing.T) { want(t, scrape(nil, address), failure.status, failure.message) })
	}
	want(t, get(nil, "/scrape"), 400, `Query parameter \"url\" is required.`)
	want(t, get(nil, "/scrape?url=a&url=b"), 400, `Parameter \"url\" must be a non-empty string.`)
}

// Whatever form of its address a client sends, Wikipedia is asked for the desktop page.
func TestScrapeNormalizesTheAddress(t *testing.T) {
	for address, want := range map[string]string{
		"http://id.m.wikipedia.org/wiki/Wiki?oldid=123#History": "https://id.wikipedia.org/wiki/Wiki",
		" HTTPS://ID.Wikipedia.ORG:443/wiki/Wiki ":              "https://id.wikipedia.org/wiki/Wiki",
		"https://id.wikipedia.org/wiki/Café_(film)":             "https://id.wikipedia.org/wiki/Caf%C3%A9_(film)",
		"https://id.wikipedia.org/wiki/caf%c3%a9_%28film%29":    "https://id.wikipedia.org/wiki/caf%c3%a9_%28film%29",
		`https://id.wikipedia.org/wiki/A b"{c}<d>`:              "https://id.wikipedia.org/wiki/A%20b%22%7Bc%7D%3Cd%3E",
		"https://id.wikipedia.org/wiki/AC/DC%2FB?a=%ZZ#%ZZ":     "https://id.wikipedia.org/wiki/AC/DC%2FB",
		"https://id.wikipedia.org/wiki//dev/null":               "https://id.wikipedia.org/wiki//dev/null",
		"https://id.wikipedia.org/x/../wiki/./Wiki":             "https://id.wikipedia.org/wiki/Wiki",
	} {
		asked := ""
		response := scrape(fakeweb.Web{"id.wikipedia.org": func(w http.ResponseWriter, r *http.Request) {
			asked = r.URL.String()
			_, _ = io.WriteString(w, strings.NewReplacer(`<html lang="en">`, "<html>", `rel="canonical"`, "").Replace(wiki))
		}}, address)
		if asked != want || !strings.Contains(response.Body.String(), `"source_url":"`+want+`","title":"Wiki","language":"id"`) {
			t.Errorf("%s asked for %s, want %s; answer %d %.200s", address, asked, want, response.Code, response.Body)
		}
	}
}

func TestScrapeFollowsRedirectsOnlyWithinWikipedia(t *testing.T) {
	internet := fakeweb.Web{"en.wikipedia.org": func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/wiki/wiki":
			w.Header().Set("Location", "/wiki/Wiki")
		case "/wiki/Loop":
			w.Header().Set("Location", "/wiki/Loop")
		case "/wiki/Away":
			w.Header().Set("Location", "https://example.com/wiki/Wiki")
		case "/wiki/Wiki":
			_, _ = io.WriteString(w, wiki)
			return
		}
		w.WriteHeader(http.StatusFound)
	}, "example.com": func(http.ResponseWriter, *http.Request) { t.Error("another site was asked") }}
	if response := scrape(internet, "https://en.wikipedia.org/wiki/wiki"); response.Code != 200 || !strings.Contains(response.Body.String(), `"title":"Wiki"`) {
		t.Errorf("a redirect gave %d %s", response.Code, response.Body)
	}
	want(t, scrape(internet, "https://en.wikipedia.org/wiki/Away"), 403, "Domain example.com is not allowed.")
	want(t, scrape(internet, "https://en.wikipedia.org/wiki/Loop"), 503, "Too many upstream redirects.")
	want(t, scrape(internet, "https://en.wikipedia.org/wiki/Nowhere"), 503, "Upstream redirect has no location.")
}

func TestScrapeFailures(t *testing.T) {
	const failed, notFound, noArticle = "Failed to fetch Wikipedia article.", "Wikipedia article not found.", "Wikipedia response does not contain an article."
	for name, tt := range map[string]struct {
		page    http.HandlerFunc
		status  int
		message string
	}{
		"missing":              {says(404, wiki), 404, notFound},
		"missing, but 200":     {says(200, strings.Replace(wiki, "hatnote", "noarticletext", 1)), 404, notFound},
		"busy":                 {says(429, wiki), 503, failed},
		"broken":               {says(500, wiki), 503, failed},
		"another page":         {says(200, "<html>Unavailable</html>"), 503, noArticle},
		"nothing":              {says(200, ""), 503, noArticle},
		"no title":             {says(200, strings.Replace(wiki, ">Wiki</span></h1>", "> </span></h1>", 1)), 503, noArticle},
		"no body":              {says(200, strings.Replace(wiki, "mw-content-text", "other", 1)), 503, noArticle},
		"nothing to read":      {says(200, `<h1>Title</h1><div id="mw-content-text"><div class="mw-parser-output"><div>Loose text</div><p> </p></div></div>`), 503, "Wikipedia article has no readable content."},
		"more than 5 MB":       {says(200, wiki+strings.Repeat(" ", 5<<20)), 503, failed},
		"nested without limit": {says(200, strings.Replace(wiki, "<p>", strings.Repeat("<div>", 2000)+"<p>", 1)), 503, failed},
	} {
		t.Run(name, func(t *testing.T) {
			want(t, scrape(fakeweb.Web{"en.wikipedia.org": tt.page}, "https://en.wikipedia.org/wiki/Wiki"), tt.status, tt.message)
		})
	}
	want(t, scrape(nil, "https://en.wikipedia.org/wiki/Wiki"), 503, failed)
}

// scrapeText reads one page whose text is content.
func scrapeText(t *testing.T, head, content string) string {
	t.Helper()
	page := "<!doctype html><html><head>" + head + `</head><body class="ns-0"><h1>Fallback <br>title</h1><h1>Other</h1><div class="mw-parser-output">` + content + "</div></body></html>"
	response := scrape(fakeweb.Web{"id.wikipedia.org": says(200, page)}, "https://id.wikipedia.org/wiki/Asal")
	if response.Code != 200 {
		t.Fatalf("got %d %s", response.Code, response.Body)
	}
	return response.Body.String()
}

func contains(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(body, part) {
			t.Errorf("%s\nlacks %s", body, part)
		}
	}
}

func TestArticleText(t *testing.T) {
	body := scrapeText(t, "", `
		<style>.x{}</style><p>Kata<br>baru&nbsp;&nbsp;dan`+"\ufeff"+`lagi &lt;b&gt; <i>mi</i>ring</p><p> </p>
		<blockquote><p>Kutipan</p><h2>Bukan bagian</h2><ul><li>dalam</li></ul></blockquote>
		<div><p>Terakhir</p></div>
		<h2><span id="">Tanpa</span> id</h2>
		<h2 id="Isi">Isi</h2><dl><dt>Istilah</dt><dd>Arti<dl><dd>Turunan</dd></dl></dd></dl><pre>a
  b</pre><ol><li>satu<li>dua</ol>
		<h6><i><b id="Akhir">Akhir</b></i></h6><h1>Diabaikan</h1><table><tr><td><p>Tabel</p></td></tr></table>`)
	contains(t, body,
		`"title":"Fallback title"`,
		`"language":"id"`,
		`"summary":"Kata baru dan lagi <b> miring\n\nKutipan Bukan bagian dalam\n\nTerakhir"`,
		`"sections":[{"title":"Tanpa id","level":2,"id":null,"content":""},`+
			`{"title":"Isi","level":2,"id":"Isi","content":"Istilah Arti Turunan\n\na b\n\nsatu dua"},`+
			`{"title":"Akhir","level":6,"id":"Akhir","content":""}]`,
		`"content":"Kata baru dan lagi <b> miring\n\nKutipan Bukan bagian dalam\n\nTerakhir\n\nTanpa id\n\nIsi\n\nIstilah Arti Turunan\n\na b\n\nsatu dua\n\nAkhir"`,
		`"images":[],"categories":[]}`,
	)
}

func TestArticleImages(t *testing.T) {
	body := scrapeText(t, "", `<p>Teks <img src="/static/a.svg"><img alt="tanpa alamat"><img src=""></p>
		<figure><img src="//upload.wikimedia.org/Caf%C3%A9_(1).jpg?x=1" alt=" Dua
		baris "><img src="//upload.wikimedia.org/Caf%C3%A9_(1).jpg?x=1" alt="ulang"></figure>
		<div class="navbox"><img src="/noise.png"></div><img src="data:image/gif;base64,R0lGOD"><img src="gambar é.png">`)
	contains(t, body, `"images":[{"url":"https://id.wikipedia.org/static/a.svg","alt":""},`+
		`{"url":"https://upload.wikimedia.org/Caf%C3%A9_(1).jpg?x=1","alt":"Dua baris"},`+
		`{"url":"https://id.wikipedia.org/wiki/gambar%20%C3%A9.png","alt":""}]`)
}

func TestArticleCanonicalAddress(t *testing.T) {
	for link, want := range map[string]string{
		"https://id.wikipedia.org/wiki/Tujuan":       "https://id.wikipedia.org/wiki/Tujuan",
		"//id.m.wikipedia.org/wiki/Tujuan?x#y":       "https://id.wikipedia.org/wiki/Tujuan",
		"/wiki/Tujuan_(b)":                           "https://id.wikipedia.org/wiki/Tujuan_(b)",
		"https://example.com/wiki/Tujuan":            "https://id.wikipedia.org/wiki/Asal",
		"https://id.wikipedia.org/w/index.php?title": "https://id.wikipedia.org/wiki/Asal",
		"": "https://id.wikipedia.org/wiki/Asal",
	} {
		contains(t, scrapeText(t, `<link rel="canonical" href="`+link+`">`, "<p>Teks</p>"), `"source_url":"`+want+`"`)
	}
}

func TestSearch(t *testing.T) {
	response := get(fakeweb.Web{"id.wikipedia.org": func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.String(), "https://id.wikipedia.org/w/api.php?action=query&list=search&srsearch=kucing+%26+anjing&srnamespace=0&srlimit=5&format=json&formatversion=2&srprop=snippet"; got != want {
			t.Errorf("asked for %s, want %s", got, want)
		}
		if r.Header.Get("Accept") != "application/json" || r.Header.Get("User-Agent") != "Hararest/1.0 (Wikipedia article scraper)" {
			t.Errorf("headers = %v", r.Header)
		}
		_, _ = io.WriteString(w, `{"batchcomplete":true,"query":{"search":[{"ns":0,"pageid":123,"title":"Kucing & anjing","snippet":"<span class=\"searchmatch\">Kucing</span> &amp;\n anjing "}]}}`)
	}}, "/search?q=+kucing+%26+anjing+")
	want := `{"status":"success","data":{"query":"kucing & anjing","language":"id","count":1,"results":[` +
		`{"page_id":123,"title":"Kucing & anjing","url":"https://id.wikipedia.org/wiki/Kucing_%26_anjing","snippet":"Kucing & anjing"}]}}`
	if response.Code != 200 || response.Body.String() != want {
		t.Errorf("got %d %s\nwant %s", response.Code, response.Body, want)
	}
}

func TestSearchKeepsTheLimit(t *testing.T) {
	found := `{"pageid":1,"title":"Satu","snippet":""},{"pageid":2,"title":"Dua","snippet":""},{"pageid":3,"title":"Tiga","snippet":""}`
	response := get(fakeweb.Web{"en.wikipedia.org": says(200, `{"query":{"search":[`+found+`]}}`)}, "/search?q=x&lang=en&limit=2")
	contains(t, response.Body.String(), `"language":"en","count":2,"results":[{"page_id":1,"title":"Satu","url":"https://en.wikipedia.org/wiki/Satu","snippet":""},{"page_id":2,`)
	response = get(fakeweb.Web{"en.wikipedia.org": says(200, `{"query":{"search":[]}}`)}, "/search?q=none&lang=en")
	contains(t, response.Body.String(), `{"query":"none","language":"en","count":0,"results":[]}`)
}

func TestSearchRefusesBadParameters(t *testing.T) {
	const length, language = "Search query must contain 1–300 characters.", "Invalid Wikipedia language."
	for query, message := range map[string]string{
		"":                               `Query parameter \"q\" is required.`,
		"?q=":                            `Parameter \"q\" must be a non-empty string.`,
		"?q=" + strings.Repeat("x", 301): length,
		"?q=" + strings.Repeat("%F0%9F%98%BA", 151): length, // Two JavaScript characters each.
		"?q=cat&lang=en.evil.com":                   language,
		"?q=cat&lang=EN":                            language,
		"?q=cat&lang=" + strings.Repeat("a", 21):    language,
		"?q=cat&limit=11":                           `Parameter \"limit\" must be an integer between 1 and 10.`,
		"?q=cat&limit=x&lang=EN":                    `Parameter \"limit\" must be an integer between 1 and 10.`,
	} {
		t.Run(query, func(t *testing.T) { want(t, get(nil, "/search"+query), 400, message) })
	}
}

func TestSearchFailures(t *testing.T) {
	const failed, invalid = "Failed to search Wikipedia.", "Invalid Wikipedia search response."
	for name, tt := range map[string]struct {
		api     http.HandlerFunc
		message string
	}{
		"broken":            {says(500, ""), failed},
		"missing":           {says(404, ""), failed},
		"HTML":              {says(200, "<html>"), invalid},
		"nothing":           {says(200, ""), invalid},
		"refused":           {says(200, `{"error":{"code":"badrequest"}}`), invalid},
		"no list":           {says(200, `{"query":{}}`), invalid},
		"null list":         {says(200, `{"query":{"search":null}}`), invalid},
		"page without id":   {says(200, `{"query":{"search":[{"title":"A","snippet":""}]}}`), invalid},
		"negative id":       {says(200, `{"query":{"search":[{"pageid":-1,"title":"A","snippet":""}]}}`), invalid},
		"id as text":        {says(200, `{"query":{"search":[{"pageid":"1","title":"A","snippet":""}]}}`), invalid},
		"no title":          {says(200, `{"query":{"search":[{"pageid":1,"title":"","snippet":""}]}}`), invalid},
		"no snippet":        {says(200, `{"query":{"search":[{"pageid":1,"title":"A"}]}}`), invalid},
		"odd after enough":  {says(200, `{"query":{"search":[{"pageid":1,"title":"A","snippet":""},null]}}`), invalid},
		"redirect to other": {http.RedirectHandler("https://example.com/", 302).ServeHTTP, ""},
	} {
		t.Run(name, func(t *testing.T) {
			response := get(fakeweb.Web{"id.wikipedia.org": tt.api}, "/search?q=cat&limit=1")
			if tt.message == "" {
				want(t, response, 403, "Domain example.com is not allowed.")
			} else {
				want(t, response, 503, tt.message)
			}
		})
	}
	want(t, get(nil, "/search?q=cat"), 503, failed)
}
