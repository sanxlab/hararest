package bilibili

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	opusID     = "1247969693541597185"
	opusLink   = "https://www.bilibili.com/opus/" + opusID
	pagePath   = "/opus/" + opusID
	detailPath = "/x/polymer/web-dynamic/v1/detail"

	opusAuthor = `{"mid":210752,"name":"Author","face":"https://i0.hdslb.com/bfs/face/avatar.jpg","pub_ts":"1789403987"}`

	threePictures = `{"url":"http://i0.hdslb.com/bfs/new_dyn/first.png","width":2880,"height":3840},` +
		`{"url":"//i0.hdslb.com/bfs/new_dyn/second.jpg","width":3840,"height":2880},` +
		`{"url":"https://i0.hdslb.com/bfs/new_dyn/third.png@264w_264h_1e_1c"}`

	threeMedia = `{"type":"image","url":"https://i0.hdslb.com/bfs/new_dyn/first.png","quality":0,"label":"Original","backupUrls":[],` +
		`"mimeType":"image/png","codecs":"","bandwidth":0,"width":2880,"height":3840,"order":1},` +
		`{"type":"image","url":"https://i0.hdslb.com/bfs/new_dyn/second.jpg","quality":0,"label":"Original","backupUrls":[],` +
		`"mimeType":"image/jpeg","codecs":"","bandwidth":0,"width":3840,"height":2880,"order":2},` +
		`{"type":"image","url":"https://i0.hdslb.com/bfs/new_dyn/third.png","quality":0,"label":"Original","backupUrls":[],` +
		`"mimeType":"image/png","codecs":"","bandwidth":0,"width":0,"height":0,"order":3}`

	captcha = `<html><title>验证码_哔哩哔哩</title><div id="risk-captcha-app"></div></html>`
)

// page is an Opus page with the given pictures. Its state holds everything
// that could confuse a reader: braces, quotes and a script that goes on.
func page(pictures string) string {
	return `<html><img src="https://i0.hdslb.com/bfs/face/avatar.jpg"><script>var first = {};</script><script>window.__INITIAL_STATE__={"detail":{` +
		`"id_str":"` + opusID + `","basic":{"title":"Author post","is_only_fans":false},"modules":[{"module_author":` + opusAuthor + `},` +
		`{"module_content":{"paragraphs":[{"text":{"nodes":[{"word":{"words":"Hey？ {braces} \"quotes\" \\ path"},"rich":null},` +
		`{"rich":{"text":"[emoji]","emoji":{"icon_url":"https://i0.hdslb.com/bfs/emote/emoji.png"}}}]}},{"text":{"nodes":[{}]}},` +
		`{"text":{"nodes":[{"word":{"words":""},"rich":{"text":"second line"}}]}},{"pic":{"pics":[` + pictures + `]}}]}}]}};` +
		`(function(){var s;(s=document.currentScript).parentNode.removeChild(s);}());</script></html>`
}

// detail is an answer of the detail API. more goes in front of its modules.
func detail(more, major string) string {
	return `{"code":0,"data":{"item":{"id_str":"` + opusID + `",` + more + `"modules":{"module_author":` + opusAuthor +
		`,"module_dynamic":{"desc":{"text":"Post description"},"major":` + major + `}}}}}`
}

func draw(items string) string {
	return `{"type":"MAJOR_TYPE_DRAW","draw":{"items":[` + strings.ReplaceAll(items, `"url"`, `"src"`) + `]}}`
}

func image(address string) string { return `{"url":"` + address + `","width":400,"height":300}` }

func opusAnswer(title, description, media string) string {
	return `{"status":"success","data":{"id":"` + opusID + `","url":"https://www.bilibili.com/opus/` + opusID + `","title":"` + title + `",` +
		`"description":"` + description + `","thumbnail":"https://i0.hdslb.com/bfs/new_dyn/first.png",` +
		`"author":{"id":210752,"name":"Author","avatar":"https://i0.hdslb.com/bfs/face/avatar.jpg"},"uploaded":1789403987,` +
		`"format":"images","requiresMerge":false,"media":[` + media + `],` + downloadHeaders + `}}`
}

func TestOpusPage(t *testing.T) {
	provider := &provider{session: "secret", answers: map[string]string{pagePath: page(threePictures)}}
	got := provider.get("", "url", opusLink+"?spm_id_from=333.1387.0.0")
	want := opusAnswer("Author post", `Hey？ {braces} \"quotes\" \\ path[emoji]\nsecond line`, threeMedia)
	if got.status != 200 || got.body != want {
		t.Errorf("answer = %d %s\nwant %s", got.status, got.body, want)
	}
	provider.expectAsked(t, opusLink)
	if cookie := provider.requests[0].Header.Get("Cookie"); cookie != "" {
		t.Errorf("the page got the cookie %q", cookie)
	}
}

func TestOpusModuleTitle(t *testing.T) {
	for modules, want := range map[string]string{
		`{"module_title":null},{"module_title":{"text":"Module title"}},{"module_title":{"text":"Other"}}`: "Module title",
		`{"module_title":{}},{"module_title":{"text":"Other"}}`:                                            "Author post",
	} {
		answer := strings.Replace(page(threePictures), `"modules":[`, `"modules":[`+modules+`,`, 1)
		got := data[struct{ Title string }](t, modules, (&provider{answers: map[string]string{pagePath: answer}}).get("", "url", opusLink))
		if got.Title != want {
			t.Errorf("%s gave the title %q, want %q", modules, got.Title, want)
		}
	}
}

func TestOpusShortLink(t *testing.T) {
	// Some links pass a page that is no post before they reach one.
	provider := &provider{answers: map[string]string{"/opus-test": "https://www.bilibili.com/read/cv1", "/read/cv1": opusLink + "/", pagePath: page(threePictures)}}
	if got := provider.get("/download", "url", "https://b23.tv/opus-test"); got.status != 200 || !strings.Contains(got.body, `"format":"images"`) {
		t.Errorf("answer = %d %s, want a post", got.status, got.body)
	}
	provider.expectAsked(t, "https://b23.tv/opus-test", "https://www.bilibili.com/read/cv1", opusLink)
}

type opusPost struct {
	Title, Description string
	Uploaded           int
	Media              []struct {
		Type, Label, URL, MimeType string
		Width, Height, Order       int
	}
}

func TestOpusPictures(t *testing.T) {
	for _, tt := range []struct {
		name, pictures string
		want           []string
	}{
		{"a GIF stays one", image("http://i0.hdslb.com/bfs/new_dyn/animation.GIF"), []string{"1 gif GIF image/gif https://i0.hdslb.com/bfs/new_dyn/animation.GIF 400x300"}},
		{"every picture once", image("//i0.hdslb.com/bfs/a.webp") + "," + image("https://i0.hdslb.com/bfs/a.webp@100w.webp") + "," + image("https://hdslb.com:443/bfs/b.jpeg?x=1"),
			[]string{"1 image Original image/webp https://i0.hdslb.com/bfs/a.webp 400x300", "2 image Original image/jpeg https://hdslb.com/bfs/b.jpeg?x=1 400x300"}},
	} {
		for source, answers := range map[string]map[string]string{
			"page": {pagePath: page(tt.pictures)}, "API": {pagePath: captcha, detailPath: detail("", draw(tt.pictures))},
		} {
			got := data[opusPost](t, tt.name, (&provider{answers: answers}).get("", "url", opusLink))
			var lines []string
			for _, item := range got.Media {
				size := strconv.Itoa(item.Width) + "x" + strconv.Itoa(item.Height)
				lines = append(lines, strings.Join([]string{strconv.Itoa(item.Order), item.Type, item.Label, item.MimeType, item.URL, size}, " "))
			}
			if !slices.Equal(lines, tt.want) {
				t.Errorf("%s from the %s: media = %q, want %q", tt.name, source, lines, tt.want)
			}
		}
	}
}

func TestOpusRefusesOtherPictures(t *testing.T) {
	const unsupported = "Unsupported Opus image URL."
	for address, message := range map[string]string{
		"javascript:alert(1)":                        unsupported,
		"ftp://i0.hdslb.com/bfs/pic.png":             unsupported,
		"https://evil.test/bfs/pic.png":              unsupported,
		"https://hdslb.com.evil.test/bfs/pic.png":    unsupported,
		"https://nothdslb.com/bfs/pic.png":           unsupported,
		"https://user:pass@i0.hdslb.com/bfs/pic.png": unsupported,
		"https://i0.hdslb.com:8080/bfs/pic.png":      unsupported,
		"https://i0.hdslb.com/other/pic.png":         unsupported,
		"https://i0.hdslb.com/bfs/../pic.png":        unsupported,
		"https://i0.hdslb.com/bfs/image.svg":         "Unsupported Opus image format.",
		"https://i0.hdslb.com/bfs/pic@1.png":         "Unsupported Opus image format.",
		"pic.png":                                    "Invalid Opus image URL.",
		"":                                           "Invalid Opus image URL.",
	} {
		provider := &provider{answers: map[string]string{pagePath: page(image(address)), detailPath: detail("", draw(image(address)))}}
		provider.get("", "url", opusLink).expectFailure(t, address, 503, message)
		if len(provider.requests) != 2 {
			t.Errorf("%s: %d requests, want the page and the API", address, len(provider.requests))
		}
	}
}

func TestOpusAnswersThatAreFinal(t *testing.T) {
	const restricted = "This Bilibili Opus post is restricted."
	for _, tt := range []struct {
		name, page string
		status     int
		message    string
	}{
		{"no pictures", page(""), 404, "No images or GIFs found in this Bilibili Opus post."},
		{"only for fans", strings.Replace(page(threePictures), `"is_only_fans":false`, `"is_only_fans":true`, 1), 403, restricted},
		{"blocked", strings.Replace(page(threePictures), `"modules":[`, `"modules":[{"module_blocked":{}},`, 1), 403, restricted},
		{"paywall", strings.Replace(page(threePictures), `"modules":[`, `"modules":[{"module_paywall":1},`, 1), 403, restricted},
		{"a login page", "https://passport.bilibili.com/login", 403, "Domain passport.bilibili.com is not allowed."},
	} {
		provider := &provider{answers: map[string]string{pagePath: tt.page, detailPath: detail("", draw(threePictures))}}
		provider.get("", "url", opusLink).expectFailure(t, tt.name, tt.status, tt.message)
		provider.expectAsked(t, opusLink)
	}
	provider := &provider{}
	provider.get("", "url", opusLink, "page", "2").expectFailure(t, "a page number", 400, "The page parameter is only supported for videos.")
	provider.expectAsked(t)
}

// When the page is of no use, the API answers instead, and only it gets the cookie.
func TestOpusFallsBackToTheAPI(t *testing.T) {
	good := page(threePictures)
	change := func(old, new string) string {
		if !strings.Contains(good, old) {
			t.Fatalf("%s is not in the fixture", old)
		}
		return strings.Replace(good, old, new, 1)
	}
	for name, page := range map[string]string{
		"CAPTCHA":                captcha,
		"blocked":                "412",
		"JSON":                   `{"code":-1}`,
		"broken state":           "<script>window.__INITIAL_STATE__={bad}</script>",
		"unfinished state":       `<script>window.__INITIAL_STATE__={"detail":`,
		"state is no object":     "<script>window.__INITIAL_STATE__=[]</script>" + good,
		"state somewhere else":   "<script>window.other={};window.__INITIAL_STATE__={}</script>",
		"another post":           change(`"id_str":"`+opusID, `"id_str":"1000310312918843446`),
		"no author":              change(`"module_author"`, `"module_other"`),
		"author without a name":  change(`"name":"Author",`, ``),
		"author ID is text":      change(`"mid":210752`, `"mid":"210752"`),
		"negative author ID":     change(`"mid":210752`, `"mid":-1`),
		"no date":                change(`"pub_ts":"1789403987"`, `"pub_ts":"soon"`),
		"title is null":          change(`"title":"Author post"`, `"title":null`),
		"no basics":              change(`"basic":{"title":"Author post","is_only_fans":false},`, ``),
		"fans only is a number":  change(`"is_only_fans":false`, `"is_only_fans":0`),
		"no modules":             change(`"modules":[`, `"modules":null,"other":[`),
		"content without a list": change(`"paragraphs":[`, `"other":[`),
		"node without words":     change(`"word":{"words":""}`, `"word":{}`),
		"text without nodes":     change(`"nodes":[{}]`, `"other":[]`),
		"fractional width":       change(`"width":2880`, `"width":2880.5`),
		"negative height":        change(`"height":3840`, `"height":-1`),
		"picture without URL":    change(`"url":"//i0.hdslb.com/bfs/new_dyn/second.jpg",`, ``),
	} {
		provider := &provider{session: "secret,cookie", answers: map[string]string{pagePath: page, detailPath: detail(`"visible":true,`, draw(threePictures))}}
		got := provider.get("", "url", opusLink)
		if want := opusAnswer("", "Post description", threeMedia); got.status != 200 || got.body != want {
			t.Errorf("%s: answer = %d %s\nwant %s", name, got.status, got.body, want)
		}
		provider.expectAsked(t, opusLink, "https://api.bilibili.com"+detailPath+"?id="+opusID)
		if page, api := cookie(provider.requests[0]), cookie(provider.requests[1]); page != "" || api != "SESSDATA=secret%2Ccookie" {
			t.Errorf("%s: cookies = %q and %q, want one for the API only", name, page, api)
		}
	}
}

func cookie(r *http.Request) string { return r.Header.Get("Cookie") }

func TestOpusLayoutsOfTheAPI(t *testing.T) {
	gif := image("https://i0.hdslb.com/bfs/new_dyn/image.gif")
	for _, tt := range []struct{ name, major, title, description string }{
		{"Opus", `{"type":"MAJOR_TYPE_OPUS","opus":{"title":"Opus title","summary":{"text":"Summary"},"pics":[` + gif + `]}}`, "Opus title", "Post description"},
		{"Opus without texts", `{"type":"MAJOR_TYPE_OPUS","opus":{"title":null,"summary":null,"pics":[` + gif + `]}}`, "", "Post description"},
		{"both", `{"type":"MAJOR_TYPE_DRAW","opus":{"title":"Opus title","pics":[]},"draw":{"items":[{"src":"https://i0.hdslb.com/bfs/new_dyn/image.gif","width":400,"height":300}]}}`, "Opus title", "Post description"},
	} {
		provider := &provider{answers: map[string]string{detailPath: detail("", tt.major)}}
		got := data[opusPost](t, tt.name, provider.get("", "url", opusLink))
		if got.Title != tt.title || got.Description != tt.description || got.Uploaded != 1789403987 || len(got.Media) != 1 || got.Media[0].Type != "gif" || got.Media[0].Width != 400 {
			t.Errorf("%s gave %+v", tt.name, got)
		}
	}
	answer := strings.Replace(detail("", `{"type":"MAJOR_TYPE_OPUS","opus":{"summary":{"text":"Summary"},"pics":[`+gif+`]}}`), `{"text":"Post description"}`, "null", 1)
	got := data[opusPost](t, "summary", (&provider{answers: map[string]string{detailPath: answer}}).get("", "url", opusLink))
	if got.Description != "Summary" {
		t.Errorf("description = %q, want the summary when there is no other text", got.Description)
	}
}

func TestOpusFailuresOfTheAPI(t *testing.T) {
	const (
		missing    = "Bilibili Opus post was not found or is unavailable."
		restricted = "This Bilibili Opus post is restricted."
		empty      = "No images or GIFs found in this Bilibili Opus post."
		response   = "Invalid Bilibili Opus API response."
		invalid    = "Invalid Bilibili Opus API details."
		author     = "Invalid Bilibili Opus details."
		down       = "Bilibili Opus page and detail API are unavailable or blocked by upstream. Try again later."
	)
	good := detail("", draw(threePictures))
	change := func(old, new string) string {
		if !strings.Contains(good, old) {
			t.Fatalf("%s is not in the fixture", old)
		}
		return strings.Replace(good, old, new, 1)
	}
	for _, tt := range []struct {
		answer  string
		status  int
		message string
	}{
		{"404", 503, down},
		{"https://www.bilibili.com/", 503, down},
		{"", 503, response},
		{"<html>blocked</html>", 503, response},
		{`{"code":null}`, 503, response},
		{`{"code":-404}`, 404, missing},
		{`{"code":4101131}`, 404, missing},
		{`{"code":62002}`, 404, missing},
		{`{"code":-101}`, 503, "Bilibili requires a valid BILIBILI_SESSDATA login cookie."},
		{`{"code":-352}`, 503, "Bilibili Opus API rejected the request (code -352)."},
		{`{"code":-412}`, 503, "Bilibili Opus API rejected the request (code -412)."},
		{`{"code":0,"data":{}}`, 503, invalid},
		{change(opusID, "123"), 503, invalid},
		{change(`"modules":{`, `"modules":{},"other":{`), 503, invalid},
		{change(`"module_author"`, `"module_other"`), 503, invalid},
		{change(`"module_dynamic"`, `"module_other"`), 503, invalid},
		{change(`{"text":"Post description"}`, `{}`), 503, invalid},
		{change(`"type":"MAJOR_TYPE_DRAW",`, ``), 503, invalid},
		{change(`"draw":{"items"`, `"draw":{"other"`), 503, invalid},
		{change(`"draw":{`, `"opus":{"title":"no pictures"},"draw":{`), 503, invalid},
		{change(`"draw":{`, `"opus":null,"draw":{`), 503, invalid},
		{detail(`"visible":null,`, "null"), 503, invalid},
		{detail(`"basic":{"is_only_fans":"no"},`, "null"), 503, invalid},
		{change(opusAuthor, "null"), 503, "Bilibili Opus author is unavailable."},
		{change(opusAuthor, "[]"), 503, author},
		{change(`"name":"Author"`, `"name":null`), 503, author},
		{detail(`"visible":false,`, draw(threePictures)), 403, restricted},
		{detail(`"basic":{"is_only_fans":true},`, draw(threePictures)), 403, restricted},
		{change(`"modules":{`, `"modules":{"module_blocked":true,`), 403, restricted},
		{change(`"modules":{`, `"modules":{"module_paywall":"yes",`), 403, restricted},
		{change(`"draw":{`, `"blocked":{},"draw":{`), 403, restricted},
		{detail("", `{"type":"MAJOR_TYPE_BLOCKED"}`), 403, restricted},
		{detail("", "null"), 404, empty},
		{detail("", `{"type":"MAJOR_TYPE_ARCHIVE"}`), 404, empty},
		{detail("", `{"type":"MAJOR_TYPE_OPUS"}`), 404, empty},
		{detail("", draw("")), 404, empty},
	} {
		provider := &provider{session: "secret", answers: map[string]string{pagePath: captcha, "/": captcha, detailPath: tt.answer}}
		provider.get("", "url", opusLink).expectFailure(t, tt.answer, tt.status, tt.message)
	}
}

func TestOpusDates(t *testing.T) {
	for date, want := range map[string]int{`"1789403987"`: 1789403987, `1789403987`: 1789403987, `" 12 "`: 12, `""`: 0, `null`: 0, `1e3`: 1000} {
		answer := strings.Replace(page(threePictures), `"1789403987"`, date, 1)
		got := data[opusPost](t, date, (&provider{answers: map[string]string{pagePath: answer}}).get("", "url", opusLink))
		if got.Uploaded != want {
			t.Errorf("pub_ts %s gave %d, want %d", date, got.Uploaded, want)
		}
	}
}
