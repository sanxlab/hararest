package twitter

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

type link struct {
	Label     string `json:"label"`
	Quality   string `json:"quality"`
	MediaType string `json:"media_type"`
	URL       string `json:"url"`
}

var (
	mediaText  = regexp.MustCompile(`(?i)download|mp4|mp3|gif|photo|image`)
	mediaURL   = regexp.MustCompile(`(?i)dl\.snapcdn\.app/get\?token=|video\.twimg\.com|pbs\.twimg\.com|\.(?:mp4|mp3|jpg|jpeg|png|webp)(?:\?|$)`)
	audio      = regexp.MustCompile(`(?i)mp3|audio`)
	image      = regexp.MustCompile(`(?i)photo|image|jpg|jpeg|png|webp`)
	inBrackets = regexp.MustCompile(`\(([^)]+)\)`)
)

// find reads broken HTML like a browser. HTML it cannot read at all is empty.
func find(html, selector string) *goquery.Selection {
	document, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return &goquery.Selection{}
	}
	return document.Find(selector)
}

// text is what an element shows, on one line.
func text(element *goquery.Selection) string {
	return strings.Join(strings.Fields(element.Text()), " ")
}

func readLinks(html string) []link {
	var links []link
	find(html, "a[href]").Each(func(_ int, element *goquery.Selection) {
		address := strings.ReplaceAll(strings.TrimSpace(element.AttrOr("href", "")), "&amp;", "&")
		label, title := text(element), element.AttrOr("title", "")
		known := slices.ContainsFunc(links, func(other link) bool { return other.URL == address })
		isMedia := mediaText.MatchString(label) || mediaText.MatchString(title) || mediaURL.MatchString(address)
		if known || !isMedia || !strings.HasPrefix(address, "http") {
			return
		}
		found := link{Label: label, MediaType: "video", URL: address}
		if hints := label + " " + title + " " + address; audio.MatchString(hints) {
			found.MediaType = "audio"
		} else if image.MatchString(hints) {
			found.MediaType = "image"
		}
		if quality := inBrackets.FindStringSubmatch(label); quality != nil {
			found.Quality = strings.TrimSpace(quality[1])
		}
		links = append(links, found)
	})
	return links
}

// explanation is what SaveTwitter says when it has no links.
func explanation(html, message string) string {
	if message != "" {
		return text(find("<div>"+message+"</div>", "div"))
	}
	var messages []string
	find(html, ".alert, .error, .text-danger").Each(func(_ int, element *goquery.Selection) {
		if shown := text(element); shown != "" {
			messages = append(messages, shown)
		}
	})
	return cmp.Or(strings.Join(messages, " | "), "No downloadable media links found in result.")
}
