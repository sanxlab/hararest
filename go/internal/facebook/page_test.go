package facebook

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// photoJSON is a picture as Facebook describes it, with sizes such as "image:472".
func photoJSON(id string, sizes ...string) string {
	versions := ""
	for _, size := range sizes {
		field, width, _ := strings.Cut(size, ":")
		versions += fmt.Sprintf(`,"%s":{"uri":"https:\/\/scontent.xx.fbcdn.net\/%s-%s.jpg","width":%s,"height":%s0}`, field, id, width, width, width)
	}
	return `{"media":{"__typename":"Photo","id":"` + id + `"` + versions + `}}`
}

func videoJSON(id string) string {
	return fmt.Sprintf(`{"media":{"__typename":"Video","id":"%[1]s","videoDeliveryLegacyFields":{`+
		`"browser_native_sd_url":"https://video.xx.fbcdn.net/%[1]s-sd.mp4","browser_native_hd_url":"https://video.xx.fbcdn.net/%[1]s-hd.mp4"},`+
		`"next":{"browser_native_hd_url":"https://video.xx.fbcdn.net/%[1]s-next.mp4"}}}`, id)
}

func album(count int, photos ...string) string {
	return fmt.Sprintf(`{"all_subattachments":{"count":%d,"nodes":[%s]}}`, count, strings.Join(photos, ","))
}

func storyJSON(id string, attachments ...string) string {
	return `{"post_id":"` + id + `","attachments":[` + strings.Join(attachments, ",") + `]}`
}

// own is the post that the link names.
func own(attachments ...string) string { return storyJSON("1711555837006452", attachments...) }

// pageWith is a Facebook page, in which every story sits in its own JSON script.
func pageWith(stories ...string) string {
	html := `<script type="application/json">{oops</script><script>{"post_id":"1711555837006452"}</script>`
	for _, story := range append([]string{storyJSON("1718054406356595", videoJSON("999"), photoJSON("998", "image:5000"))}, stories...) {
		html += "\n" + `<script type="application/json" data-sjs>{"require":[{"data":{` + "\n" + `"node":` + story + `}}]}</script>`
	}
	return html
}

type answer struct {
	Data struct {
		Thumbnail string
		Videos    []struct{ URL, FSize string }
		Images    []struct {
			URL           string
			Width, Height int
		}
		PhotoCount int
	}
}

// names are the files of a successful answer, such as "71-1080.jpg".
func names(t *testing.T, status int, body string) (files []string, found answer) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), &found); err != nil || status != 200 {
		t.Fatalf("got %d %s", status, body)
	}
	for _, video := range found.Data.Videos {
		if video.FSize == "" {
			t.Errorf("%s has no size", video.URL)
		}
		files = append(files, video.URL[strings.LastIndex(video.URL, "/")+1:])
	}
	for _, image := range found.Data.Images {
		files = append(files, image.URL[strings.LastIndex(image.URL, "/")+1:])
	}
	return files, found
}

const storyPath = "/story.php?story_fbid=1711555837006452&id=100044561550831"

func TestPublicPost(t *testing.T) {
	fake := &facebook{helper: &reply{200, foundAtHome}, pages: map[string]string{storyPath: pageWith(own(
		album(2, photoJSON("72", "image:472", "viewer_image:1080"), photoJSON("71", "image:1080", "viewer_image:472")),
	))}}
	status, body := fake.get(t, post)
	want := `{"status":"success","data":{"thumbnail":"https://scontent.xx.fbcdn.net/72-1080.jpg","videos":[],"images":[` +
		`{"url":"https://scontent.xx.fbcdn.net/72-1080.jpg","width":1080,"height":10800},` +
		`{"url":"https://scontent.xx.fbcdn.net/71-1080.jpg","width":1080,"height":10800}],"photoCount":2}}`
	if status != 200 || body != want {
		t.Errorf("got  %d %s\nwant     %s", status, body, want)
	}
	if fake.sent != nil || fake.runs != nil {
		t.Errorf("asked the helper %q and started %q for a public post", fake.sent, fake.runs)
	}
}

func TestWhatBelongsToThePost(t *testing.T) {
	const thumbnail = `<meta property="og:image" content="https://scontent.xx.fbcdn.net/t.jpg?a=1&amp;b=2">`
	storyID := base64.StdEncoding.EncodeToString([]byte("S:_I1000:1711555837006452"))
	two := own(photoJSON("71", "viewer_image:1080"), photoJSON("72", "viewer_image:1080"))
	for name, tt := range map[string]struct {
		address string
		page    string
		files   []string
	}{
		"video":                 {post, pageWith(own(videoJSON("55"))) + thumbnail, []string{"55-hd.mp4", "55-sd.mp4"}},
		"shared from elsewhere": {post, pageWith(`{"post_id":"1711555837006452","attachments":[],"attached_story":` + storyJSON("9", videoJSON("55")) + `}`), []string{"55-hd.mp4", "55-sd.mp4"}},
		"video in several parts": {post, pageWith(own(`{"__typename":"Video","id":"55"}`, videoJSON("56"), videoJSON("55"), `{"__typename":"Video","id":"55","browser_native_hd_url":"https://video.xx.fbcdn.net/late.mp4"}`)),
			[]string{"55-hd.mp4", "55-sd.mp4", "56-hd.mp4", "56-sd.mp4"}},
		"photos and a video": {post, pageWith(own(album(3, photoJSON("71", "image:9"), videoJSON("55"), photoJSON("72", "image:9")))), []string{"55-hd.mp4", "55-sd.mp4", "71-9.jpg", "72-9.jpg"}},
		"numbers as text": {post, pageWith(own(`{"__typename":"Photo","id":"71","viewer_image":{"uri":"https://scontent.xx.fbcdn.net/71-a.jpg","width":" 1080 ","height":"NaN"},"image":{"uri":"https://scontent.xx.fbcdn.net/71-b.jpg","width":900}}`,
			photoJSON("72", "image:9"))), []string{"71-a.jpg", "72-9.jpg"}},
		"unusable entries": {post, pageWith(own(photoJSON("71", "image:9"), photoJSON("72", "image:9"), photoJSON("73"), photoJSON("", "image:9"), `{"__typename":"Photo","id":"74","image":{"uri":"https://192.168.0.5/x.jpg","width":9}}`,
			`{"__typename":"User","id":"75","image":{"uri":"https://scontent.xx.fbcdn.net/face.jpg","width":9}}`)), []string{"71-9.jpg", "72-9.jpg"}},
		"short number": {"https://www.facebook.com/NASA/posts/123456?a=12345", pageWith(storyJSON("12345", photoJSON("73", "image:9")), storyJSON("123456", photoJSON("71", "image:9"), photoJSON("72", "image:9"))),
			[]string{"71-9.jpg", "72-9.jpg"}},
		"old permalink": {"https://www.facebook.com/permalink.php?story_fbid=1711555837006452&id=1000", pageWith(two), []string{"71-1080.jpg", "72-1080.jpg"}},
		"pfbid link":    {"https://www.facebook.com/NASA/posts/pfbid02BkPXTGsUbD5sLL", pageWith(two, `{"storyID":"x"}`, `{"storyID":"`+storyID+`"}`), []string{"71-1080.jpg", "72-1080.jpg"}},
		"permalink":     {"https://www.facebook.com/groups/1234567/permalink/1711555837006452/", pageWith(two), []string{"71-1080.jpg", "72-1080.jpg"}},
		"linked photo": {"https://www.facebook.com/photo/?fbid=1711533607008675&set=pcb.1711555837006452",
			pageWith(photoJSON("1711533607008676", "image:1080"), photoJSON("1711533607008675", "image:1080"), two), []string{"1711533607008675-1080.jpg"}},
		"linked photo, old address": {"https://www.facebook.com/photo.php?fbid=1711533607008675", pageWith(photoJSON("1711533607008675", "image:1080")), []string{"1711533607008675-1080.jpg"}},
		"linked photo in an album":  {"https://www.facebook.com/NASA/photos/a.123456789/1711533607008675/", pageWith(photoJSON("1711533607008675", "image:1080")), []string{"1711533607008675-1080.jpg"}},
	} {
		t.Run(name, func(t *testing.T) {
			address, _ := url.Parse(tt.address)
			fake := &facebook{helper: &reply{200, foundAtHome}, pages: map[string]string{address.RequestURI(): tt.page}}
			status, body := fake.get(t, tt.address)
			files, answer := names(t, status, body)
			if !slices.Equal(files, tt.files) {
				t.Errorf("got %q, want %q", files, tt.files)
			}
			if answer.Data.PhotoCount != len(answer.Data.Images) || fake.sent != nil || fake.runs != nil {
				t.Errorf("counted %d photos, asked the helper %q and started %q", answer.Data.PhotoCount, fake.sent, fake.runs)
			}
			if strings.Contains(tt.page, "og:image") && answer.Data.Thumbnail != "https://scontent.xx.fbcdn.net/t.jpg?a=1&b=2" {
				t.Errorf("the thumbnail is %q", answer.Data.Thumbnail)
			}
		})
	}
}

// A post shows its only photo in a small size; the page of the photo has the full one.
func TestOnlyPhoto(t *testing.T) {
	const photoPage = "/photo/?fbid=71"
	for name, tt := range map[string]struct {
		pages  map[string]string
		helper *reply
		files  []string
		log    string
	}{
		"full size":      {map[string]string{photoPage: pageWith(photoJSON("71", "image:1198"))}, nil, []string{"71-1198.jpg"}, ""},
		"same size":      {map[string]string{photoPage: pageWith(photoJSON("71", "image:516"))}, &reply{200, foundAtHome}, []string{"71-516.jpg"}, ""},
		"smaller":        {map[string]string{photoPage: pageWith(photoJSON("71", "image:100"))}, &reply{200, foundAtHome}, []string{"hd.mp4"}, ""},
		"no photo there": {map[string]string{photoPage: pageWith()}, nil, []string{"71-516.jpg"}, ""},
		"no such page":   {nil, nil, []string{"71-516.jpg"}, `msg="Facebook photo page failed; keeping the small photo"`},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &facebook{helper: tt.helper, pages: map[string]string{storyPath: pageWith(own(photoJSON("71", "photo_image:516")))}}
			for address, html := range tt.pages {
				fake.pages[address] = html
			}
			log := logged(func() {
				status, body := fake.get(t, post)
				if files, _ := names(t, status, body); !slices.Equal(files, tt.files) {
					t.Errorf("got %q, want %q", files, tt.files)
				}
			})
			if want := []string{post, "https://www.facebook.com" + photoPage}; !slices.Equal(fake.opened, want) {
				t.Errorf("opened %q, want %q", fake.opened, want)
			}
			if !strings.Contains(log, tt.log) {
				t.Errorf("logged %s, want %s", log, tt.log)
			}
		})
	}
}

func TestLongAlbum(t *testing.T) {
	pages := map[string]string{storyPath: pageWith(own(album(7, photoJSON("71", "viewer_image:1080"), photoJSON("72", "viewer_image:1080"))))}
	fake := &facebook{pages: pages, helper: &reply{200, `{"thumbnail":null,"formats":[],"photoCount":3,"images":[
		{"url":"https://scontent.xx.fbcdn.net/71.jpg","width":1,"height":2},{"url":"https://192.168.0.5/x.jpg","width":1,"height":2},null,
		{"url":"https://scontent.xx.fbcdn.net/73.jpg","width":1,"height":2}]}`}}
	status, body := fake.get(t, post)
	want := `{"status":"success","data":{"thumbnail":"","videos":[],"images":[{"url":"https://scontent.xx.fbcdn.net/71.jpg","width":1,"height":2},` +
		`{"url":"https://scontent.xx.fbcdn.net/73.jpg","width":1,"height":2}],"photoCount":3}}`
	if status != 200 || body != want {
		t.Errorf("got  %d %s\nwant     %s", status, body, want)
	}
	if want := []string{`POST /facebook application/json {"url":"` + post + `"}`}; !slices.Equal(fake.sent, want) {
		t.Errorf("the helper got %q, want %q", fake.sent, want)
	}
	fake.helper.body = strings.Replace(fake.helper.body, `"photoCount":3`, `"photoCount":1`, 1)
	if _, body := fake.get(t, post); !strings.HasSuffix(body, `"photoCount":2}}`) {
		t.Errorf("two photos counted as one: %s", body)
	}
	// What a visitor sees is better than nothing.
	for _, helper := range []*reply{nil, {}, {429, `{"error":"busy"}`}, {422, `{"error":"lookup_failed","detail":"No video found in this post"}`}, {200, "{}"}} {
		fake.helper = helper
		status, body := fake.get(t, post)
		if files, answer := names(t, status, body); !slices.Equal(files, []string{"71-1080.jpg", "72-1080.jpg"}) || answer.Data.PhotoCount != 7 {
			t.Errorf("with the helper %v got %q, %d photos", helper, files, answer.Data.PhotoCount)
		}
	}
}

func TestPartOfAPost(t *testing.T) {
	for name, tt := range map[string]struct{ page, file string }{
		"one photo of several": {pageWith(own(album(3, photoJSON("71", "image:516")))), "71-516.jpg"},
		"one video of two":     {pageWith(own(`{"media":{"__typename":"Video","id":"5"}}`, `{"__typename":"Video","id":"6","browser_native_sd_url":"https://video.xx.fbcdn.net/6-sd.mp4"}`)), "6-sd.mp4"},
	} {
		fake := &facebook{pages: map[string]string{storyPath: tt.page}, helper: &reply{}}
		status, body := fake.get(t, post)
		if files, _ := names(t, status, body); !slices.Equal(files, []string{tt.file}) || len(fake.opened) != 1 {
			t.Errorf("%s: got %q after %q", name, files, fake.opened)
		}
	}
}

func TestPostHiddenFromVisitors(t *testing.T) {
	for name, html := range map[string]string{
		"no media": pageWith(own(`{"media":null}`)), "another post": pageWith(), "no post": "", "video without a link": pageWith(own(`{"media":{"__typename":"Video","id":"5"}}`)),
	} {
		t.Run(name, func(t *testing.T) {
			fake := &facebook{pages: map[string]string{storyPath: html}, helper: &reply{200, foundAtHome}}
			if status, body := fake.get(t, post); status != 200 || body != homeVideo || fake.runs != nil {
				t.Errorf("got %d %s after starting %q", status, body, fake.runs)
			}
			fake.helper = &reply{422, `{"error":"lookup_failed","detail":"No video found in this post"}`}
			if status, body := fake.get(t, post); status != 404 || body != nothing {
				t.Errorf("without media got %d %s", status, body)
			}
			fake.helper = nil
			if status, body := fake.get(t, post); status != 404 || body != hidden {
				t.Errorf("without a helper got %d %s", status, body)
			}
		})
	}
}

// Facebook sends data-center visitors to its login page.
func TestLoginPage(t *testing.T) {
	const share = "https://www.facebook.com/share/p/1JwRXGzQk8/"
	login := func(next string) string { return "/login/?next=" + url.QueryEscape(next) + "&rdid=x" }
	again := "/Login.php?next=" + url.QueryEscape(post)
	for name, tt := range map[string]struct {
		next   string
		opened int    // Addresses asked for: the link, the login page and what it leads to.
		sent   string // What the helper is asked in the end.
	}{
		"to the post":     {post, 3, post},
		"to a login page": {"https://www.facebook.com" + again, 3, post},
		"to another host": {"https://evil.example/story.php", 2, share},
		"to a file":       {"file:///etc/passwd", 2, share},
		"to another use":  {"ftp://www.facebook.com/story.php", 2, share},
		"to no address":   {"not a url", 2, share},
	} {
		t.Run(name, func(t *testing.T) {
			// The login page says nothing about the post, whatever is in it.
			fake := &facebook{helper: &reply{200, foundAtHome}, stderr: unclear, pages: map[string]string{
				"/share/p/1JwRXGzQk8/": "-> " + login(tt.next), login(tt.next): pageWith(), again: pageWith(), storyPath: pageWith(own(`{"media":null}`)),
			}}
			if status, body := fake.get(t, share); status != 200 || body != homeVideo {
				t.Errorf("got %d %s", status, body)
			}
			if len(fake.opened) != tt.opened || slices.ContainsFunc(fake.opened, func(address string) bool { return !strings.HasPrefix(address, "https://www.facebook.com/") }) {
				t.Errorf("opened %q", fake.opened)
			}
			if want := []string{`POST /facebook application/json {"url":"` + tt.sent + `"}`}; !slices.Equal(fake.sent, want) || fake.runs != nil {
				t.Errorf("the helper got %q, want %q; started %q", fake.sent, want, fake.runs)
			}
		})
	}
}
