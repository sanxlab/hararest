package pixiv

import (
	"context"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

const maxPages = 1000

var errNoArtwork = apperr.New(502, "Pixiv could not retrieve the requested artwork.")

type artwork struct {
	ID          optional `json:"id,omitzero"`
	Title       optional `json:"title,omitzero"`
	Description string   `json:"description"`
	Author      optional `json:"author,omitzero"`
	URLs        []string `json:"urls"`
	NSFW        bool     `json:"nsfw"`
	XRestrict   float64  `json:"xRestrict"`
	Tags        []string `json:"tags"`
}

// details is what Pixiv says about one artwork.
type details struct {
	ID, Title, UserName optional
	Description         string
	XRestrict           float64
	PageCount           any
	Tags                struct{ Tags []struct{ Tag string } }
	URLs                struct{ Original string }
	UserIllusts         map[string]struct{ URL string } // Small pictures of the artist's works, by id.
}

func (s *Service) findArtwork(ctx context.Context, id string) (*artwork, error) {
	answer, err := s.ask(ctx, "illust/"+id)
	if err != nil || answer.Error {
		return nil, errNoArtwork
	}
	if !answer.hasBody() {
		return nil, apperr.New(502, "Invalid Pixiv response")
	}
	var known details
	answer.read(&known)
	urls, err := s.originals(ctx, id, known)
	if err != nil {
		return nil, err
	}
	if len(urls) == 0 {
		return nil, errNoArtwork
	}
	tags := []string{}
	for _, tag := range known.Tags.Tags {
		if tag.Tag != "" {
			tags = append(tags, tag.Tag)
		}
	}
	return &artwork{
		ID: known.ID, Title: known.Title, Description: known.Description, Author: known.UserName, URLs: urls,
		NSFW: isNSFW(known.XRestrict, tags), XRestrict: known.XRestrict, Tags: tags,
	}, nil
}

// originals lists the pictures of an artwork in full size.
func (s *Service) originals(ctx context.Context, id string, known details) ([]string, error) {
	// The list of pages is asked for even when the details have an address: for
	// some NSFW works only the list has one.
	pages, err := s.pages(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(pages) > 0 {
		return slices.DeleteFunc(pages, func(address string) bool { return address == "" }), nil
	}
	if known.URLs.Original != "" {
		return []string{known.URLs.Original}, nil
	}
	if small := known.UserIllusts[id].URL; small != "" {
		return s.guessOriginals(ctx, small, known.PageCount)
	}
	return nil, nil
}

// pages returns the address of every page, empty for a page whose address
// Pixiv hides. An R-18 work may have no list of pages at all.
func (s *Service) pages(ctx context.Context, id string) ([]string, error) {
	answer, err := s.ask(ctx, "illust/"+id+"/pages")
	if err != nil || !answer.hasBody() {
		return nil, nil
	}
	var pages []details
	answer.read(&pages)
	if pages == nil || len(pages) > maxPages {
		return nil, apperr.New(502, "Invalid Pixiv page data")
	}
	if answer.Error {
		return nil, nil
	}
	addresses := make([]string, len(pages))
	for i, page := range pages {
		addresses[i] = page.URLs.Original
	}
	return addresses, nil
}

var datedPath = regexp.MustCompile(`img/(.*?_p)0`)

// guessOriginals finds pictures whose addresses Pixiv hides. They share their
// path with the small picture, for example 2026/08/01/12/05/25/147878257_p0;
// only the extension is unknown.
func (s *Service) guessOriginals(ctx context.Context, small string, pageCount any) ([]string, error) {
	count := 1.0
	if pageCount != nil {
		count, _ = pageCount.(float64)
	}
	if count < 1 || count > maxPages || count != math.Trunc(count) {
		return nil, apperr.New(502, "Invalid Pixiv page count")
	}
	match := datedPath.FindStringSubmatch(small)
	if match == nil {
		return nil, nil
	}
	base := "https://i.pximg.net/img-original/img/" + match[1]
	for _, extension := range []string{".jpg", ".png", ".gif"} {
		// A HEAD answer states the size of the picture, which may be over the usual limit.
		probe := netguard.Request{Method: http.MethodHead, URL: base + "0" + extension, Header: headers, MaxBytes: math.MaxInt64 - 1}
		if _, err := s.client.Do(ctx, probe); err != nil {
			continue
		}
		urls := make([]string, int(count))
		for i := range urls {
			urls[i] = base + strconv.Itoa(i) + extension
		}
		return urls, nil
	}
	return nil, apperr.New(404, "Original Pixiv media is unavailable.")
}

var nsfwTag = regexp.MustCompile(`(?i)r-?18`)

func isNSFW(restriction float64, tags []string) bool {
	return restriction > 0 || slices.ContainsFunc(tags, nsfwTag.MatchString)
}
