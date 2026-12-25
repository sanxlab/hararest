package bilibili

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

var (
	stateAssignment = regexp.MustCompile(`^\s*window\.__INITIAL_STATE__\s*=\s*`)
	pictureFormat   = regexp.MustCompile(`(?i)\.(gif|png|jpe?g|webp)$`)

	errPage       = errors.New("the Opus page has no usable data")
	errRestricted = apperr.New(403, "This Bilibili Opus post is restricted.")
)

// post is an Opus: a text with pictures.
type post struct {
	ID            string            `json:"id"`
	URL           string            `json:"url"`
	Title         string            `json:"title"`
	Description   string            `json:"description"`
	Thumbnail     string            `json:"thumbnail"`
	Author        author            `json:"author"`
	Uploaded      float64           `json:"uploaded"`
	Format        string            `json:"format"`
	RequiresMerge bool              `json:"requiresMerge"`
	Media         []picture         `json:"media"`
	Headers       map[string]string `json:"headers"`
}

type picture struct {
	Type       string      `json:"type"` // image or gif
	URL        string      `json:"url"`
	Quality    int         `json:"quality"`
	Label      string      `json:"label"`
	BackupURLs []string    `json:"backupUrls"`
	MIMEType   string      `json:"mimeType"`
	Codecs     string      `json:"codecs"`
	Bandwidth  int         `json:"bandwidth"`
	Width      json.Number `json:"width"`
	Height     json.Number `json:"height"`
	Order      int         `json:"order"`
}

// opus reads a post from its page, or from the API when the page is a CAPTCHA.
func (s *Service) opus(ctx context.Context, id string) (*post, error) {
	result, err := s.opusPage(ctx, id)
	// The API must not override an explicit restriction or an empty post.
	if err != nil && apperr.Status(err) >= 500 {
		return s.opusAPI(ctx, id)
	}
	return result, err
}

func (s *Service) opusPage(ctx context.Context, id string) (*post, error) {
	page, err := s.client.Page(ctx, netguard.Request{URL: "https://www.bilibili.com/opus/" + id, Header: headers}, []string{"www.bilibili.com"})
	if err != nil {
		return nil, err
	}
	return readPage(page.Body, id)
}

func (s *Service) opusAPI(ctx context.Context, id string) (*post, error) {
	answer, err := s.client.Page(ctx, netguard.Request{URL: api + "/x/polymer/web-dynamic/v1/detail?id=" + id, Header: s.apiHeaders}, []string{"api.bilibili.com"})
	if err != nil {
		return nil, apperr.New(502, "Bilibili Opus page and detail API are unavailable or blocked by upstream. Try again later.")
	}
	return readDynamic(answer.Body, id)
}

func readPage(page []byte, id string) (*post, error) {
	var check checker
	detail := need[object](&check, pageState(page), "detail")
	basic := need[object](&check, detail, "basic")
	result := &post{ID: id, Title: optional[string](&check, basic, "title")}
	restricted := optional[bool](&check, basic, "is_only_fans")
	check.expect(need[string](&check, detail, "id_str") == id)

	var lines []string
	var pictures []picture
	titled := false
	for _, module := range list[object](&check, need[[]any](&check, detail, "modules")) {
		restricted = restricted || says(module["module_blocked"]) || says(module["module_paywall"])
		if from := nullable[object](&check, module, "module_author"); from != nil {
			if author, uploaded := readAuthor(&check, from); result.Author.ID == "" {
				result.Author, result.Uploaded = author, uploaded
			}
		}
		if from := nullable[object](&check, module, "module_title"); from != nil {
			if title := optional[string](&check, from, "text"); !titled {
				result.Title, titled = cmp.Or(title, result.Title), true
			}
		}
		for _, paragraph := range list[object](&check, inside[[]any](&check, module, "module_content", "paragraphs")) {
			line := ""
			for _, node := range list[object](&check, inside[[]any](&check, paragraph, "text", "nodes")) {
				line += cmp.Or(inside[string](&check, node, "word", "words"), inside[string](&check, node, "rich", "text"))
			}
			if line != "" {
				lines = append(lines, line)
			}
			pictures = append(pictures, readPictures(&check, inside[[]any](&check, paragraph, "pic", "pics"), "url")...)
		}
	}
	if check.failed {
		return nil, errPage
	}
	if restricted {
		return nil, errRestricted
	}
	result.Description = strings.Join(lines, "\n")
	return result.finish(pictures)
}

// pageState reads the JSON that a page assigns to window.__INITIAL_STATE__. It
// never runs the script.
func pageState(page []byte) object {
	document, err := goquery.NewDocumentFromReader(bytes.NewReader(page))
	if err != nil {
		return nil
	}
	for _, script := range document.Find("script").EachIter() {
		text := script.Text()
		assignment := stateAssignment.FindString(text)
		if assignment == "" {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(text[len(assignment):]))
		decoder.UseNumber()
		var state object
		_ = decoder.Decode(&state) // Without a state every check fails.
		return state
	}
	return nil
}

func readDynamic(body []byte, id string) (*post, error) {
	code, data := envelope(body)
	switch code {
	case "0":
	case "":
		return nil, apperr.New(502, "Invalid Bilibili Opus API response.")
	case "-404", "4101131", "62002":
		return nil, apperr.New(404, "Bilibili Opus post was not found or is unavailable.")
	case "-101":
		return nil, errLogin
	default:
		return nil, apperr.Newf(502, "Bilibili Opus API rejected the request (code %s).", code)
	}

	var check checker
	from, _ := data.(object)
	item := need[object](&check, from, "item")
	modules := need[object](&check, item, "modules")
	dynamic := need[object](&check, modules, "module_dynamic")
	major := nullable[object](&check, dynamic, "major")
	kind := inside[string](&check, dynamic, "major", "type")
	result := &post{ID: id, Description: inside[string](&check, dynamic, "desc", "text")}
	pictures := map[string][]picture{}
	if opus := optional[object](&check, major, "opus"); opus != nil {
		result.Title = nullable[string](&check, opus, "title")
		result.Description = cmp.Or(result.Description, inside[string](&check, opus, "summary", "text"))
		pictures["MAJOR_TYPE_OPUS"] = readPictures(&check, need[[]any](&check, opus, "pics"), "url")
	}
	if draw := optional[object](&check, major, "draw"); draw != nil {
		pictures["MAJOR_TYPE_DRAW"] = readPictures(&check, need[[]any](&check, draw, "items"), "src")
	}
	restricted := optional[bool](&check, optional[object](&check, item, "basic"), "is_only_fans") ||
		says(modules["module_blocked"]) || says(modules["module_paywall"]) || says(major["blocked"]) || kind == "MAJOR_TYPE_BLOCKED"
	if _, sent := item["visible"]; sent && !need[bool](&check, item, "visible") {
		restricted = true
	}
	_, sent := modules["module_author"]
	check.expect(sent && need[string](&check, item, "id_str") == id)
	if check.failed {
		return nil, apperr.New(502, "Invalid Bilibili Opus API details.")
	}
	if restricted {
		return nil, errRestricted
	}
	if from := nullable[object](&check, modules, "module_author"); from != nil {
		result.Author, result.Uploaded = readAuthor(&check, from)
	}
	if check.failed {
		return nil, apperr.New(502, "Invalid Bilibili Opus details.")
	}
	return result.finish(pictures[kind])
}

// says reports whether a mark such as module_blocked is set, whatever its type.
func says(mark any) bool {
	return mark != nil && mark != false && mark != "" && mark != json.Number("0")
}

func readAuthor(check *checker, from object) (author, float64) {
	found := author{
		ID:     need[json.Number](check, from, "mid"),
		Name:   need[string](check, from, "name"),
		Avatar: optional[string](check, from, "face"),
	}
	check.expect(whole(float(found.ID), 0))
	return found, timestamp(check, from["pub_ts"])
}

// timestamp reads a time that Bilibili writes as a number or as text.
func timestamp(check *checker, value any) float64 {
	text := ""
	switch value := value.(type) {
	case nil:
	case json.Number:
		text = value.String()
	case string:
		text = strings.TrimSpace(value)
	default:
		check.failed = true
	}
	if text == "" {
		return 0
	}
	seconds, err := strconv.ParseFloat(text, 64)
	check.expect(err == nil && whole(seconds, 0))
	return seconds
}

// readPictures reads pictures whose address is called address. Their addresses
// are checked later, by finish.
func readPictures(check *checker, items []any, address string) []picture {
	var pictures []picture
	for _, from := range list[object](check, items) {
		picture := picture{
			URL:    need[string](check, from, address),
			Width:  optional[json.Number](check, from, "width"),
			Height: optional[json.Number](check, from, "height"),
		}
		check.expect(whole(float(picture.Width), 0) && whole(float(picture.Height), 0))
		pictures = append(pictures, picture)
	}
	return pictures
}

// finish adds the pictures to a post, each of them once.
func (p *post) finish(pictures []picture) (*post, error) {
	if p.Author.ID == "" {
		return nil, apperr.New(502, "Bilibili Opus author is unavailable.")
	}
	seen := map[string]bool{}
	for _, picture := range pictures {
		address, extension, err := original(picture.URL)
		if err != nil {
			return nil, err
		}
		if seen[address] {
			continue
		}
		seen[address] = true
		picture.Type, picture.Label = "image", "Original"
		if extension == "gif" {
			picture.Type, picture.Label = "gif", "GIF"
		}
		picture.URL, picture.BackupURLs, picture.Order = address, []string{}, len(p.Media)+1
		picture.MIMEType = "image/" + strings.Replace(extension, "jpg", "jpeg", 1)
		p.Media = append(p.Media, picture)
	}
	if len(p.Media) == 0 {
		return nil, apperr.New(404, "No images or GIFs found in this Bilibili Opus post.")
	}
	p.URL, p.Thumbnail = "https://www.bilibili.com/opus/"+p.ID, p.Media[0].URL
	p.Format, p.Headers = "images", headers
	return p, nil
}

// original is the address of a picture in full size, and its file extension.
func original(raw string) (address, extension string, err error) {
	target, err := parseURL(raw)
	if err != nil {
		return "", "", apperr.New(502, "Invalid Opus image URL.")
	}
	if (target.Scheme != "http" && target.Scheme != "https") || target.User != nil || target.Port() != "" ||
		!netguard.AllowedHost(target.Host, []string{"hdslb.com"}) || !strings.HasPrefix(target.Path, "/bfs/") {
		return "", "", apperr.New(502, "Unsupported Opus image URL.")
	}
	target.Scheme = "https"
	// What follows an @ asks for a smaller version.
	target.Path, _, _ = strings.Cut(target.Path, "@")
	target.RawPath, _, _ = strings.Cut(target.RawPath, "@")
	format := pictureFormat.FindStringSubmatch(target.Path)
	if format == nil {
		return "", "", apperr.New(502, "Unsupported Opus image format.")
	}
	return target.String(), strings.ToLower(format[1]), nil
}
