package threads

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

var leadingNumber = regexp.MustCompile(`^[+-]?\d+`)

type item struct {
	Index             *int   `json:"index,omitempty"`
	Label             string `json:"label,omitempty"`
	MediaType         string `json:"media_type,omitempty"`
	Username          string `json:"username,omitempty"`
	Caption           string `json:"caption,omitempty"`
	ThumbnailURL      string `json:"thumbnail_url,omitempty"`
	ProfilePictureURL string `json:"profile_picture_url,omitempty"`
	DownloadURL       string `json:"download_url"`
	OriginalMediaURL  string `json:"original_media_url,omitempty"`
}

// readItems reads the files that Threadster offers for download. Each belongs
// to a tab, whose label tells its kind.
func readItems(page *goquery.Document) []item {
	labels := map[int]string{}
	for _, tab := range page.Find(".download__items_tabs__item").EachIter() {
		if index, label := readIndex(tab), cleanText(tab.Text()); index != nil && label != "" {
			labels[*index] = label
		}
	}
	var items []item
	for _, element := range page.Find(".download_item").EachIter() {
		file := readFileURL(element)
		if file == nil {
			continue
		}
		images := element.Find(`img[src]:not([src=""])`)
		found := item{
			Index:             readIndex(element),
			Username:          cleanText(element.Find(".download__item__profile_pic span").First().Text()),
			Caption:           cleanText(element.Find(".download__item__caption__text").First().Text()),
			ThumbnailURL:      images.Eq(0).AttrOr("src", ""),
			ProfilePictureURL: images.Eq(1).AttrOr("src", ""),
			DownloadURL:       file.String(),
			OriginalMediaURL:  readToken(file.Query().Get("token")),
		}
		if found.Index != nil {
			found.Label = labels[*found.Index]
		}
		if found.Label != "" {
			found.MediaType = mediaType(found.Label)
		}
		items = append(items, found)
	}
	return items
}

// readIndex is the number that connects a file with its tab.
func readIndex(element *goquery.Selection) *int {
	value := strings.TrimSpace(element.AttrOr("data-index", ""))
	index, err := strconv.Atoi(leadingNumber.FindString(value))
	if err != nil {
		return nil
	}
	return &index
}

// readFileURL is where the button of a file leads, or nil if that is no web
// address.
func readFileURL(element *goquery.Selection) *url.URL {
	link := strings.TrimSpace(element.Find("a.download__item__download_btn").First().AttrOr("href", ""))
	if link == "" {
		return nil
	}
	reference, err := url.Parse(link)
	if err != nil {
		return nil
	}
	home := &url.URL{Scheme: "https", Host: "threadster.app", Path: "/"}
	return parseURL(home.ResolveReference(reference).String())
}

// readToken is the address of the original file, which is in the payload of the
// JSON Web Token that Threadster adds to its links.
func readToken(token string) string {
	_, rest, _ := strings.Cut(token, ".")
	payload, _, _ := strings.Cut(rest, ".")
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(payload, "="))
	if err != nil {
		return ""
	}
	var original struct{ URL string }
	if json.Unmarshal(decoded, &original) != nil {
		return ""
	}
	return original.URL
}

func mediaType(label string) string {
	label = strings.ToLower(label)
	switch {
	case strings.Contains(label, "video"):
		return "video"
	case strings.Contains(label, "gif"):
		return "gif"
	case strings.Contains(label, "image"), strings.Contains(label, "photo"):
		return "image"
	}
	return "media"
}

// cleanText trims every line of text and leaves out the empty ones.
func cleanText(text string) string {
	var lines []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}
