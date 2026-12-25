package facebook

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strings"

	"github.com/sanxlab/hararest/go/internal/netguard"
)

// Facebook embeds the data of a post or photo page as JSON. Such a page also
// carries other posts, comments and suggested reels, so media is taken only
// from the post the link names. deploy/home-helper/server.py follows the same
// rules for the logged-in page; keep the two in step.

var (
	dataScript = regexp.MustCompile(`(?s)<script type="application/json"[^>]*>(.*?)</script>`)
	// Posts, photos and unresolved share links, as opposed to reels and videos.
	postPath   = regexp.MustCompile(`^/(?:story\.php|permalink\.php|photo(?:\.php)?)/?$|/(?:posts|permalink|photos|share)/`)
	photoPath  = regexp.MustCompile(`^/photo(?:\.php)?/?$|/photos/`)
	longNumber = regexp.MustCompile(`\d{6,}`)
)

// publicPost is what a visitor sees of a post.
type publicPost struct {
	media
	complete  bool   // Nothing is known to be missing.
	photoPage string // Has the full size of the only photo, which the post shows in a small one.
}

func isPost(address string) bool {
	link, err := netguard.ParseURL(address)
	return err == nil && postPath.MatchString(link.EscapedPath())
}

func readPost(from page) publicPost {
	var scripts []any
	for _, script := range dataScript.FindAllSubmatch(from.html, -1) {
		scripts = append(scripts, parseJSON(script[1]))
	}
	if id := linkedPhoto(from.address); id != "" {
		post := publicPost{media: media{Videos: []video{}, Images: []image{}}}
		for _, photo := range readPhotos(scripts) {
			if photo.id == id {
				post.Images, post.PhotoCount, post.complete = []image{photo.image}, 1, true
			}
		}
		return post
	}

	var parts []any
	posts := linkedPosts(from.address, scripts)
	for story := range walk(scripts) {
		if id := story.text("post_id"); id != "" && posts[id] {
			parts = append(parts, story.get("attachments"), story.get("attached_story"))
		}
	}
	photos, clips := readPhotos(parts), readClips(parts)
	post := publicPost{media: media{Videos: []video{}, Images: []image{}, PhotoCount: len(photos)}, complete: len(photos)+len(clips) > 0}
	for _, photo := range photos {
		post.Images = append(post.Images, photo.image)
	}
	for _, clip := range clips {
		post.Videos = append(post.Videos, clip.versions...)
		post.complete = post.complete && len(clip.versions) > 0
	}
	// The page itself shows five photos at most.
	for item := range walk(parts) {
		album, _ := item.get("all_subattachments").(object)
		post.PhotoCount = max(post.PhotoCount, int(number(album.get("count")))-len(clips))
	}
	if post.PhotoCount == 1 && len(photos) == 1 {
		post.photoPage = "https://www.facebook.com/photo/?fbid=" + photos[0].id
	}
	post.complete = post.complete && len(photos) >= post.PhotoCount && post.photoPage == ""
	return post
}

// linkedPhoto is the number of the photo that address names, if it names one.
func linkedPhoto(address string) string {
	link, err := netguard.ParseURL(address)
	if err != nil || !photoPath.MatchString(link.EscapedPath()) {
		return ""
	}
	if query := link.Query(); query.Has("fbid") {
		return query.Get("fbid")
	}
	numbers := longNumber.FindAllString(link.EscapedPath(), -1)
	if len(numbers) == 0 {
		return ""
	}
	return numbers[len(numbers)-1]
}

// linkedPosts are the numbers in address, one of which is that of the post.
func linkedPosts(address string, scripts []any) map[string]bool {
	posts := map[string]bool{}
	for _, id := range longNumber.FindAllString(address, -1) {
		posts[id] = true
	}
	if strings.Contains(address, "pfbid") {
		// Such links hide the number; the page names it as base64("S:_I<user>:<post>:<post>").
		for item := range walk(scripts) {
			name, _ := base64.RawStdEncoding.DecodeString(strings.TrimRight(item.text("storyID"), "="))
			if ids := strings.Split(string(name), ":"); len(ids) > 2 {
				for _, id := range ids[2:] {
					posts[id] = true
				}
			}
		}
	}
	return posts
}

type photo struct {
	id string
	image
}

// readPhotos finds the largest version of every photo, in page order.
func readPhotos(items []any) []photo {
	var photos []photo
	for item := range walk(items) {
		id := item.text("id")
		if item.text("__typename") != "Photo" || id == "" {
			continue
		}
		for _, name := range []string{"viewer_image", "photo_image", "image"} {
			version, _ := item.get(name).(object)
			link := cdnURL(version.get("uri"))
			if link == "" {
				continue
			}
			found := image{URL: link, Width: number(version.get("width")), Height: number(version.get("height"))}
			known := slices.IndexFunc(photos, func(other photo) bool { return other.id == id })
			if known < 0 {
				photos = append(photos, photo{id, found})
			} else if found.Width > photos[known].Width {
				photos[known].image = found
			}
		}
	}
	return photos
}

type clip struct {
	id       string
	versions []video
}

// readClips finds the links of every video, in page order.
func readClips(items []any) []clip {
	var clips []clip
	for item := range walk(items) {
		id := item.text("id")
		if item.text("__typename") != "Video" || id == "" {
			continue
		}
		known := slices.IndexFunc(clips, func(other clip) bool { return other.id == id })
		if known < 0 {
			clips = append(clips, clip{id: id})
			known = len(clips) - 1
		}
		if len(clips[known].versions) > 0 {
			continue
		}
		for _, version := range versions {
			for part := range walk(item) {
				if link := cdnURL(part.get(version.field)); link != "" {
					clips[known].versions = append(clips[known].versions, video{Quality: version.quality, URL: link})
					break
				}
			}
		}
	}
	return clips
}

// object is a JSON object that keeps the order of its fields, so that media is
// found in page order.
type object []field

type field struct {
	name  string
	value any
}

func (o object) get(name string) any {
	for _, field := range o {
		if field.name == name {
			return field.value
		}
	}
	return nil
}

func (o object) text(name string) string {
	text, _ := o.get(name).(string)
	return text
}

// number reads a number, also one written as text. Anything else is 0.
func number(value any) (number float64) {
	_ = json.Unmarshal(fmt.Append(nil, value), &number)
	return number
}

// walk yields every object in value, in page order.
func walk(value any) iter.Seq[object] {
	return func(yield func(object) bool) { visit(value, yield) }
}

func visit(value any, yield func(object) bool) bool {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			if !visit(item, yield) {
				return false
			}
		}
	case object:
		if !yield(value) {
			return false
		}
		for _, field := range value {
			if !visit(field.value, yield) {
				return false
			}
		}
	}
	return true
}

// parseJSON returns nil for anything that is not JSON.
func parseJSON(data []byte) any {
	if !json.Valid(data) {
		return nil
	}
	return parseValue(json.NewDecoder(bytes.NewReader(data)))
}

func parseValue(decoder *json.Decoder) any {
	token, _ := decoder.Token() // Valid JSON fails only for a number that is far too large; it becomes nil.
	switch token {
	case json.Delim('['):
		var list []any
		for decoder.More() {
			list = append(list, parseValue(decoder))
		}
		_, _ = decoder.Token()
		return list
	case json.Delim('{'):
		var fields object
		for decoder.More() {
			name, _ := decoder.Token()
			fields = append(fields, field{name.(string), parseValue(decoder)})
		}
		_, _ = decoder.Token()
		return fields
	}
	return token
}
