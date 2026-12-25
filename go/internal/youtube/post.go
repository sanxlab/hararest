package youtube

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

type postInfo struct {
	ID       string  `json:"id"`
	URL      string  `json:"url"`
	Text     string  `json:"text"`
	Author   string  `json:"author"`
	Photos   []photo `json:"photos"`
	VideoURL string  `json:"videoUrl,omitempty"`
}

type photo struct {
	URL string `json:"url"`
}

var (
	postHosts  = []string{"youtube.com", "www.youtube.com", "m.youtube.com"}
	imageHosts = []string{"yt3.ggpht.com", "yt3.googleusercontent.com"}

	postPath     = regexp.MustCompile(`^/post/(Ug[A-Za-z0-9_-]{10,100})/?$`)
	pageData     = regexp.MustCompile(`(?:var\s+ytInitialData|window\["ytInitialData"\]|ytInitialData)\s*=\s*`)
	videoID      = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	imageOptions = regexp.MustCompile(`=.+$`)
)

// post reads the text and the pictures of a community post.
func (s *Service) post(ctx context.Context, raw string) (*postInfo, error) {
	target, err := netguard.ParseURL(raw)
	if err != nil {
		return nil, err
	}
	id := postPath.FindStringSubmatch(target.EscapedPath())
	if id == nil || !slices.Contains(postHosts, strings.ToLower(target.Hostname())) {
		return nil, apperr.New(400, "Invalid YouTube post URL.")
	}
	page, err := s.client.Page(ctx, netguard.Request{
		URL:    "https://www.youtube.com/post/" + id[1] + "?hl=en",
		Header: map[string]string{"User-Agent": "Mozilla/5.0", "Accept-Language": "en-US,en;q=0.9"},
	}, []string{"youtube.com"})
	if own, ok := errors.AsType[*apperr.Error](err); ok {
		return nil, own
	} else if err != nil {
		return nil, apperr.New(502, "Gagal mengambil post YouTube. Coba lagi sebentar.")
	}
	return readPost(page.Body, id[1])
}

func readPost(page []byte, id string) (*postInfo, error) {
	post := findPost(initialData(page), id)
	if post == nil {
		return nil, apperr.New(404, "YouTube post not found or unavailable.")
	}
	attachment := field(post, "backstageAttachment")
	images, several := field(attachment, "postMultiImageRenderer", "images").([]any)
	if !several {
		images = []any{attachment}
	}
	if len(images) > 20 {
		return nil, apperr.New(422, "YouTube post has too many images (maximum 20).")
	}
	photos := []photo{}
	for _, image := range images {
		original := photo{originalImage(field(image, "backstageImageRenderer", "image", "thumbnails"))}
		if original.URL != "" && !slices.Contains(photos, original) {
			photos = append(photos, original)
		}
	}
	videoURL := ""
	if video, _ := field(attachment, "videoRenderer", "videoId").(string); videoID.MatchString(video) {
		videoURL = "https://www.youtube.com/watch?v=" + video
	}
	if len(photos) == 0 && videoURL == "" {
		return nil, apperr.New(422, "Post YouTube ini tidak memiliki gambar atau video yang bisa diunduh.")
	}
	return &postInfo{
		ID: id, URL: "https://www.youtube.com/post/" + id,
		Text: plainText(field(post, "contentText")), Author: plainText(field(post, "authorText")),
		Photos: photos, VideoURL: videoURL,
	}, nil
}

// initialData finds the data of the page in its scripts. It only parses JSON
// and never runs a script that the page supplies.
func initialData(page []byte) (data any) {
	document, err := goquery.NewDocumentFromReader(bytes.NewReader(page))
	if err != nil {
		return nil
	}
	document.Find("script").EachWithBreak(func(_ int, script *goquery.Selection) bool {
		source := script.Text()
		assignment := pageData.FindStringIndex(source)
		if assignment == nil || !strings.HasPrefix(source[assignment[1]:], "{") {
			return true
		}
		return json.NewDecoder(strings.NewReader(source[assignment[1]:])).Decode(&data) != nil
	})
	return data
}

// findPost searches the whole tree: a post sits at another place on each kind
// of page, next to other posts and comments.
func findPost(data any, id string) any {
	for pending := []any{data}; len(pending) > 0; {
		next := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		switch node := next.(type) {
		case []any:
			pending = append(pending, node...)
		case map[string]any:
			for _, name := range []string{"backstagePostRenderer", "postRenderer"} {
				if post := node[name]; field(post, "postId") == id {
					return post
				}
			}
			for _, name := range slices.Sorted(maps.Keys(node)) {
				pending = append(pending, node[name])
			}
		}
	}
	return nil
}

// field follows names down into nested objects; nil when one is missing.
func field(value any, names ...string) any {
	for _, name := range names {
		node, _ := value.(map[string]any)
		value = node[name]
	}
	return value
}

func plainText(value any) string {
	if text, ok := field(value, "simpleText").(string); ok {
		return text
	}
	runs, _ := field(value, "runs").([]any)
	var text strings.Builder
	for _, run := range runs {
		part, _ := field(run, "text").(string)
		text.WriteString(part)
	}
	return text.String()
}

// originalImage turns the largest thumbnail into the address of the full
// picture: thumbnails are square crops.
func originalImage(value any) string {
	thumbnails, _ := value.([]any)
	area := func(thumbnail any) float64 {
		width, _ := field(thumbnail, "width").(float64)
		height, _ := field(thumbnail, "height").(float64)
		return width * height
	}
	slices.SortStableFunc(thumbnails, func(a, b any) int { return cmp.Compare(area(b), area(a)) })
	for _, thumbnail := range thumbnails {
		raw, _ := field(thumbnail, "url").(string)
		target, err := url.Parse(raw)
		if err != nil || target.Scheme != "https" || target.User != nil || !slices.Contains(imageHosts, target.Host) {
			continue
		}
		target.Path, target.RawPath = imageOptions.ReplaceAllString(target.Path, "=s0"), ""
		return target.String()
	}
	return ""
}
