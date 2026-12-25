package youtube

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
)

const postID = "UgkxThicaK5068CU3syx8JA0BFhKqE5OgZa3"

type object = map[string]any

func picture(name string) object {
	return object{"backstageImageRenderer": object{"image": object{"thumbnails": []any{
		object{"url": "https://yt3.ggpht.com/" + name + "=s288-c-fcrop64=1,0000ffff", "width": 288, "height": 288},
		object{"url": "https://yt3.ggpht.com/" + name + "=s736-c-fcrop64=1,0000ffff", "width": 736, "height": 736},
	}}}}
}

func pictures(count int) object {
	images := make([]any, count)
	for i := range images {
		images[i] = picture(fmt.Sprint("image", i))
	}
	return object{"postMultiImageRenderer": object{"images": images}}
}

// postPage is a page with another post, comments and, at the end, our post.
func postPage(attachment any) string {
	data, err := json.Marshal(object{"contents": []any{
		object{"backstagePostRenderer": object{"postId": "other", "backstageAttachment": picture("wrong")}}, "text", 5, nil,
		object{"backstagePostThreadRenderer": object{"post": object{"backstagePostRenderer": object{
			"postId": postID, "authorText": object{"simpleText": "Author"}, "authorThumbnail": object{"thumbnails": []any{object{"url": "https://yt3.ggpht.com/avatar=s88"}}},
			"contentText":         object{"runs": []any{object{"text": "Caption with } brace and \" quote "}, object{"text": "🫪"}, object{}}},
			"backstageAttachment": attachment,
		}}}},
	}})
	if err != nil {
		panic(err)
	}
	return `<html><script>var other = {"a": 1};</script><script nonce="x">var ytInitialData = ` + string(data) + `; window.after = {};</script></html>`
}

func photos(names ...string) string {
	list := []string{}
	for _, name := range names {
		list = append(list, `{"url":"https://yt3.ggpht.com/`+name+`=s0"}`)
	}
	return "[" + strings.Join(list, ",") + "]"
}

func TestPost(t *testing.T) {
	const intro = `{"status":"success","data":{"id":"` + postID + `","url":"https://www.youtube.com/post/` + postID + `",` +
		`"text":"Caption with } brace and \" quote 🫪","author":"Author","photos":`
	untimely := `{"status":"fail","message":"Post YouTube ini tidak memiliki gambar atau video yang bisa diunduh."}`
	missing := `{"status":"fail","message":"YouTube post not found or unavailable."}`
	for _, tt := range []struct {
		name, page string
		status     int
		want       string
	}{
		{"ten pictures", postPage(pictures(10)), 200, intro + photos("image0", "image1", "image2", "image3", "image4", "image5", "image6", "image7", "image8", "image9") + `}}`},
		{"one picture", postPage(picture("single")), 200, intro + photos("single") + `}}`},
		{"the same picture twice", postPage(object{"postMultiImageRenderer": object{"images": []any{picture("a"), picture("b"), picture("a")}}}), 200, intro + photos("a", "b") + `}}`},
		{"a video", postPage(object{"videoRenderer": object{"videoId": "dQw4w9WgXcQ", "thumbnail": object{"thumbnails": []any{object{"url": "https://yt3.ggpht.com/x=s1"}}}}}), 200,
			intro + `[],"videoUrl":"https://www.youtube.com/watch?v=dQw4w9WgXcQ"}}`},
		{"no post", `<script>var ytInitialData = {};</script>`, 404, missing},
		{"broken JSON", `<script>var ytInitialData = {bad};</script>`, 404, missing},
		{"unfinished JSON", `<script>var ytInitialData = {"a": {"b": 1}`, 404, missing},
		{"no page data", `<p>Sign in</p>`, 404, missing},
		{"a poll", postPage(object{"pollRenderer": object{}}), 422, untimely},
		{"no attachment", postPage(nil), 422, untimely},
		{"a private picture", postPage(object{"backstageImageRenderer": object{"image": object{"thumbnails": []any{
			object{"url": "http://127.0.0.1/internal", "width": 9, "height": 9}, object{"url": "https://yt3.ggpht.com.evil.test/a=s1"},
			object{"url": "https://user@yt3.ggpht.com/a=s1"}, object{"url": "https://yt3.ggpht.com:8443/a=s1"}, object{"url": 5}, "text",
		}}}}), 422, untimely},
		{"an invalid video", postPage(object{"videoRenderer": object{"videoId": "../../evil"}}), 422, untimely},
		{"too many pictures", postPage(pictures(21)), 422, `{"status":"fail","message":"YouTube post has too many images (maximum 20)."}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := setup(t, "")
			var asked []string
			s.client = fakeweb.Web{"www.youtube.com": func(w http.ResponseWriter, r *http.Request) {
				asked = append(asked, r.URL.String()+" "+r.Header.Get("User-Agent")+" "+r.Header.Get("Accept-Language"))
				_, _ = io.WriteString(w, tt.page)
			}}.Client()
			// Tracking parameters are dropped.
			expect(t, get(t, s, "/post", "url", "https://m.youtube.com/post/"+postID+"?surface=shorts&data=tracking"), tt.status, tt.want)
			if want := "https://www.youtube.com/post/" + postID + "?hl=en Mozilla/5.0 en-US,en;q=0.9"; len(asked) != 1 || asked[0] != want {
				t.Errorf("asked for %q, want %q", asked, want)
			}
		})
	}
}

func TestRefusesOtherPostAddresses(t *testing.T) {
	s := setup(t, "")
	for _, address := range []string{
		"https://youtu.be/post/" + postID, "https://music.youtube.com/post/" + postID, "https://youtube.com/watch?v=x",
		"https://youtube.com/post/invalid", "https://youtube.com/post/" + postID + "/more", "https://youtube.com/a/post/" + postID,
	} {
		expect(t, get(t, s, "/post", "url", address), 400, `{"status":"fail","message":"Invalid YouTube post URL."}`)
	}
}

func TestPostFailures(t *testing.T) {
	redirect := func(target string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", target)
			w.WriteHeader(http.StatusFound)
		}
	}
	unavailable := `{"status":"error","message":"Gagal mengambil post YouTube. Coba lagi sebentar."}`
	for name, tt := range map[string]struct {
		web    fakeweb.Web
		status int
		want   string
	}{
		"no connection": {fakeweb.Web{}, 503, unavailable},
		"an error":      {fakeweb.Web{"www.youtube.com": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) }}, 503, unavailable},
		"a redirect away": {fakeweb.Web{"www.youtube.com": redirect("https://accounts.google.com/signin")}, 403,
			`{"status":"fail","message":"Domain accounts.google.com is not allowed."}`},
		"a redirect inside": {fakeweb.Web{"www.youtube.com": redirect("https://consent.youtube.com/m"), "consent.youtube.com": func(w http.ResponseWriter, _ *http.Request) {}}, 404,
			`{"status":"fail","message":"YouTube post not found or unavailable."}`},
	} {
		t.Run(name, func(t *testing.T) {
			s := setup(t, "")
			s.client = tt.web.Client()
			expect(t, get(t, s, "/post", "url", "https://www.youtube.com/post/"+postID), tt.status, tt.want)
		})
	}
}
