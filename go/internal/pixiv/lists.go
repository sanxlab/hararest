package pixiv

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// work is an artwork in a list. Its id is a text or a number.
type work struct {
	ID                   any
	Title, URL, UserName string
	XRestrict            float64
	Tags                 []any
	PageCount            any
	Width, Height        optional
}

func (w work) isNSFW() bool {
	tags := make([]string, len(w.Tags))
	for i, tag := range w.Tags {
		tags[i], _ = tag.(string)
	}
	return isNSFW(w.XRestrict, tags)
}

type match struct {
	ID        any     `json:"id"`
	Title     string  `json:"title"`
	URL       string  `json:"url"` // Of a small picture.
	Author    string  `json:"author"`
	NSFW      bool    `json:"nsfw"`
	XRestrict float64 `json:"xRestrict"`
	Tags      []any   `json:"tags"`
}

func (s *Service) findWorks(ctx context.Context, query, mode string) ([]match, error) {
	word := netguard.EncodeURIComponent(query)
	answer, err := s.ask(ctx, "search/artworks/"+word+"?word="+word+"&order=date_d&mode="+mode+"&p=1&s_mode=s_tag_full")
	if err != nil || answer.Error {
		return nil, apperr.New(502, "Pixiv search is currently unavailable.")
	}
	var body struct{ IllustManga struct{ Data []work } }
	answer.read(&body)
	matches := []match{}
	for _, work := range body.IllustManga.Data {
		if !truthy(work.ID) || work.Title == "" || work.URL == "" || work.UserName == "" { // An advertisement.
			continue
		}
		matches = append(matches, match{
			ID: work.ID, Title: work.Title, URL: work.URL, Author: work.UserName,
			NSFW: work.isNSFW(), XRestrict: work.XRestrict, Tags: list(work.Tags),
		})
		if len(matches) == 10 {
			break
		}
	}
	return matches, nil
}

type profile struct {
	User     person     `json:"user"`
	Artworks []creation `json:"artworks"`
}

type person struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Comment    string `json:"comment,omitempty"`
	Avatar     string `json:"avatar,omitempty"`
	Premium    bool   `json:"premium"`
	TwitterURL string `json:"twitterUrl,omitempty"`
}

type creation struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	URL       string   `json:"url"`
	NSFW      bool     `json:"nsfw"`
	XRestrict float64  `json:"xRestrict"`
	Tags      []any    `json:"tags"`
	PageCount float64  `json:"pageCount"`
	Width     optional `json:"width,omitzero"`
	Height    optional `json:"height,omitzero"`
}

// filter says which works of an artist to leave out.
type filter struct{ onlyNSFW, onlySafe bool }

func (s *Service) findUser(ctx context.Context, id string, filter filter) (*profile, error) {
	answer, err := s.ask(ctx, "user/"+id+"?full=1")
	if err != nil || answer.Error {
		return nil, apperr.New(502, "Pixiv user information is currently unavailable.")
	}
	if !answer.hasBody() {
		return nil, apperr.New(502, "Invalid Pixiv user response")
	}
	var body struct {
		UserID, Premium                any
		Name, Comment, Image, ImageBig string
		Social                         struct{ Twitter struct{ URL string } }
	}
	answer.read(&body)
	user := person{
		ID: id, Name: body.Name, Comment: body.Comment, Avatar: cmp.Or(body.ImageBig, body.Image),
		Premium: truthy(body.Premium), TwitterURL: body.Social.Twitter.URL,
	}
	if truthy(body.UserID) {
		user.ID = text(body.UserID)
	}
	return &profile{user, creations(s.newestWorks(ctx, id), filter)}, nil
}

// newestWorks lists what the profile page of an artist shows, newest first.
// Without it the profile is still useful, so a failure gives an empty list.
func (s *Service) newestWorks(ctx context.Context, id string) []work {
	answer, err := s.ask(ctx, "user/"+id+"/profile/top?lang=en")
	if err != nil || answer.Error {
		return nil
	}
	var body struct{ Illusts, Manga map[string]work }
	answer.read(&body)
	var works []work
	for _, group := range []map[string]work{body.Illusts, body.Manga} {
		for _, key := range slices.Sorted(maps.Keys(group)) {
			works = append(works, group[key])
		}
	}
	age := func(work work) float64 {
		number, _ := strconv.ParseFloat(text(work.ID), 64)
		return number
	}
	slices.SortStableFunc(works, func(a, b work) int { return cmp.Compare(age(b), age(a)) })
	return works
}

func creations(works []work, filter filter) []creation {
	creations := []creation{}
	for _, work := range works {
		nsfw := work.isNSFW()
		if !truthy(work.ID) || work.URL == "" || (filter.onlyNSFW && !nsfw) || (filter.onlySafe && nsfw) {
			continue
		}
		pages, known := work.PageCount.(float64)
		if !known {
			pages = 1
		}
		creations = append(creations, creation{
			ID: text(work.ID), Title: work.Title, URL: work.URL, NSFW: nsfw, XRestrict: work.XRestrict,
			Tags: list(work.Tags), PageCount: pages, Width: work.Width, Height: work.Height,
		})
		if len(creations) == 15 {
			break
		}
	}
	return creations
}

// optional is a value handed on as it came: null stays null, and a missing one
// is left out by omitzero.
type optional struct {
	value any
	sent  bool
}

func (o *optional) UnmarshalJSON(encoded []byte) error {
	o.sent = true
	return json.Unmarshal(encoded, &o.value)
}

func (o optional) MarshalJSON() ([]byte, error) { return web.Encode(o.value) }

func (o optional) IsZero() bool { return !o.sent }

// truthy reports whether a JSON value counts as present in JavaScript.
func truthy(value any) bool { return value != nil && value != "" && value != 0.0 && value != false }

// text writes an id that came as a text or as a number.
func text(id any) string {
	if text, ok := id.(string); ok {
		return text
	}
	number, _ := json.Marshal(id)
	return string(number)
}

// list makes sure that a list without entries is [] in JSON, not null.
func list(values []any) []any {
	if values == nil {
		return []any{}
	}
	return values
}
