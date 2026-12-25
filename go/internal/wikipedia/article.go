package wikipedia

import (
	"bytes"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

var errNotFound = apperr.New(404, "Wikipedia article not found.")

type article struct {
	SourceURL  string    `json:"source_url"`
	Title      string    `json:"title"`
	Language   string    `json:"language"`
	Summary    string    `json:"summary"`
	Content    string    `json:"content"`
	Sections   []section `json:"sections"`
	Images     []image   `json:"images"`
	Categories []string  `json:"categories"`
}

type section struct {
	Title   string  `json:"title"`
	Level   int     `json:"level"`
	ID      *string `json:"id"`
	Content string  `json:"content"`
}

type image struct {
	URL string `json:"url"`
	Alt string `json:"alt"`
}

const (
	// Parts of a page that are not the article.
	noise = "script, style, .mw-editsection, sup.reference, .hatnote, .navbox, .vertical-navbox, .sidebar, .ambox, " +
		".metadata, .toc, #toc, .reflist, .mw-references-wrap"
	// Parts that hold images, but no running text.
	media = "table, figure, .thumb, .gallery"
)

// parse reads the article in a page that was fetched from source.
func parse(page []byte, source *url.URL) (*article, error) {
	document, err := goquery.NewDocumentFromReader(bytes.NewReader(page))
	if err != nil {
		return nil, err
	}
	title := document.Find("#firstHeading").Text()
	if title == "" {
		title = document.Find("h1").First().Text()
	}
	title = clean(title)
	body := document.Find("#mw-content-text .mw-parser-output, body > .mw-parser-output").First()
	if document.Find(".noarticletext, #noarticletext").Length() > 0 {
		return nil, errNotFound
	}
	if title == "" || body.Length() == 0 {
		return nil, apperr.New(502, "Wikipedia response does not contain an article.")
	}

	found := &article{SourceURL: source.String(), Title: title, Categories: []string{}}
	for _, category := range document.Find("#mw-normal-catlinks li a").EachIter() {
		found.Categories = append(found.Categories, clean(category.Text()))
	}
	body.Find(noise).Remove()
	found.Images = images(body, source)
	body.Find(media).Remove()
	text := outline{sections: []section{}}
	text.read(body.Get(0))
	if len(text.blocks) == 0 {
		return nil, apperr.New(502, "Wikipedia article has no readable content.")
	}
	found.Summary = strings.Join(text.lead, "\n\n")
	found.Content = strings.Join(text.blocks, "\n\n")
	found.Sections = text.sections

	link := document.Find(`link[rel="canonical"]`).AttrOr("href", "")
	if canonical, err := articleURL(source, link); err == nil {
		found.SourceURL = canonical.String()
	}
	if found.Language = document.Find("html").AttrOr("lang", ""); found.Language == "" {
		found.Language, _, _ = strings.Cut(source.Host, ".")
	}
	return found, nil
}

func images(body *goquery.Selection, source *url.URL) []image {
	images, seen := []image{}, map[string]bool{}
	for _, element := range body.Find("img").EachIter() {
		link := element.AttrOr("src", "")
		address, err := resolve(source, link)
		if link == "" || err != nil || (address.Scheme != "https" && address.Scheme != "http") || seen[address.String()] {
			continue
		}
		seen[address.String()] = true
		images = append(images, image{address.String(), clean(element.AttrOr("alt", ""))})
	}
	return images
}

// outline is the text of an article, divided by its headings.
type outline struct {
	lead, blocks []string // The lead is what comes before the first heading.
	sections     []section
}

func (o *outline) read(node *html.Node) {
	for child := range node.ChildNodes() {
		switch child.DataAtom {
		case atom.P, atom.Ul, atom.Ol, atom.Dl, atom.Pre, atom.Blockquote:
			o.addText(text(child))
			continue // Everything inside belongs to that text.
		case atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
			o.addHeading(child)
		}
		o.read(child)
	}
}

func (o *outline) addText(text string) {
	if text == "" {
		return
	}
	o.blocks = append(o.blocks, text)
	if len(o.sections) == 0 {
		o.lead = append(o.lead, text)
		return
	}
	last := &o.sections[len(o.sections)-1]
	last.Content = strings.TrimPrefix(last.Content+"\n\n"+text, "\n\n")
}

func (o *outline) addHeading(heading *html.Node) {
	title := text(heading)
	if title == "" {
		return
	}
	o.blocks = append(o.blocks, title)
	added := section{Title: title, Level: int(heading.Data[1] - '0')}
	// Older pages have the id on an element inside the heading.
	element := goquery.NewDocumentFromNode(heading)
	for _, id := range []string{element.AttrOr("id", ""), element.Find("[id]").AttrOr("id", "")} {
		if id != "" && added.ID == nil {
			added.ID = &id
		}
	}
	o.sections = append(o.sections, added)
}

// text returns what a person reads in node. Line breaks and list entries
// separate words, although the markup has no blank there.
func text(node *html.Node) string {
	var content strings.Builder
	var write func(*html.Node)
	write = func(node *html.Node) {
		if node.Type == html.TextNode {
			content.WriteString(node.Data)
			return
		}
		apart := slices.Contains([]atom.Atom{atom.Br, atom.Li, atom.Dt, atom.Dd, atom.P}, node.DataAtom)
		if apart {
			content.WriteByte(' ')
		}
		for child := range node.ChildNodes() {
			write(child)
		}
		if apart {
			content.WriteByte(' ')
		}
	}
	write(node)
	return clean(content.String())
}

// clean joins the words of text with single spaces.
func clean(text string) string { return strings.Join(strings.FieldsFunc(text, blank), " ") }

// blank reports what JavaScript calls white space, which includes the byte
// order mark but not U+0085.
func blank(char rune) bool {
	return char == '\ufeff' || (unicode.IsSpace(char) && char != '\u0085')
}
