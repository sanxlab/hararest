package pinterest

import (
	"cmp"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

var usernameFormat = regexp.MustCompile(`^[a-zA-Z0-9_\-.]+$`)

// options are the parameters of Pinterest's own API.
type options struct {
	Query     string `json:"query,omitempty"`
	Username  string `json:"username,omitempty"`
	PageSize  int    `json:"page_size,omitempty"`
	Scope     string `json:"scope,omitempty"`
	SourceURL string `json:"source_url,omitempty"`
}

// item is a pin in the API.
type item struct {
	ID            string
	GridTitle     string `json:"grid_title"`
	Title         string
	Description   string
	AltText       string `json:"alt_text"`
	AutoAltText   string `json:"auto_alt_text"`
	NativeCreator *owner `json:"native_creator"`
	Pinner        *owner
	Images        struct {
		Original *picture `json:"orig"`
		Width736 *picture `json:"736x"`
	}
}

type owner struct {
	Username string
	FullName string `json:"full_name"`
}

type result struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	Images []string `json:"images"`
	Author string   `json:"author"`
	Link   string   `json:"link"`
}

type results struct {
	Results []result `json:"results"`
}

type user struct {
	Username  string `json:"username"`
	FullName  string `json:"fullName"`
	Bio       string `json:"bio,omitempty"`
	Avatar    string `json:"avatar,omitempty"`
	Followers any    `json:"followers,omitempty"`
	Following any    `json:"following,omitempty"`
	Pins      any    `json:"pinsCount,omitempty"`
	Boards    any    `json:"boardsCount,omitempty"`
}

type profile struct {
	User user     `json:"user"`
	Pins []result `json:"pins"`
}

func (s *Service) search(ctx context.Context, query string) (*results, error) {
	source := "/search/pins/?q=" + netguard.EncodeURIComponent(query)
	items, err := s.items(ctx, "BaseSearchResource", "www/search/[scope].js", source, options{Query: query, PageSize: 10, Scope: "pins", SourceURL: source})
	if err != nil {
		return nil, err
	}
	pins := []result{}
	for _, item := range items {
		pins = item.appendTo(pins, item.Images.Original, cmp.Or(item.Description, item.AltText, item.AutoAltText), "")
	}
	return &results{pins[:min(10, len(pins))]}, nil
}

// user reads a profile and some of its pins. target is a username or the address
// of the profile.
func (s *Service) user(ctx context.Context, target string) (*profile, error) {
	name, err := username(target)
	if err != nil {
		return nil, err
	}
	account, err := s.account(ctx, name)
	if err != nil {
		return nil, err
	}
	items, err := s.items(ctx, "UserPinsResource", "www/[username]/[slug].js", "/"+name+"/", options{Username: name, PageSize: 15})
	if err != nil || len(items) == 0 {
		// Pinterest does not list the pins of every user. What a search for the
		// name finds is better than nothing.
		if found, err := s.search(ctx, name); err == nil {
			return &profile{*account, found.Results}, nil
		}
	}
	pins := []result{}
	for _, item := range items {
		pins = item.appendTo(pins, cmp.Or(item.Images.Original, item.Images.Width736), cmp.Or(item.GridTitle, item.Title, item.Description, item.AltText), name)
	}
	return &profile{*account, pins[:min(15, len(pins))]}, nil
}

func (s *Service) account(ctx context.Context, name string) (*user, error) {
	data, err := s.ask(ctx, "UserResource", "www/[username].js", "/"+name+"/", options{Username: name})
	if err != nil {
		return nil, err
	}
	var found struct {
		owner
		About       string
		XLargeImage string `json:"image_xlarge_url"`
		LargeImage  string `json:"image_large_url"`
		MediumImage string `json:"image_medium_url"`
		Followers   any    `json:"follower_count"`
		Following   any    `json:"following_count"`
		Pins        any    `json:"pin_count"`
		Boards      any    `json:"board_count"`
	}
	_ = json.Unmarshal(data, &found)
	return &user{
		Username:  cmp.Or(found.Username, name),
		FullName:  cmp.Or(found.FullName, found.Username, name),
		Bio:       found.About,
		Avatar:    cmp.Or(found.XLargeImage, found.LargeImage, found.MediumImage),
		Followers: count(found.Followers),
		Following: count(found.Following),
		Pins:      count(found.Pins),
		Boards:    count(found.Boards),
	}, nil
}

// count is value if it is a number, and nothing otherwise.
func count(value any) any {
	if number, ok := value.(float64); ok {
		return number
	}
	return nil
}

// username reads the name from a username or the address of a profile.
func username(target string) (string, error) {
	target = strings.TrimSpace(target)
	address := target
	if !strings.HasPrefix(address, "http://") && !strings.HasPrefix(address, "https://") {
		address = "https://" + address
	}
	if profile, err := netguard.ParseURL(address); err == nil && netguard.AllowedHost(profile.Hostname(), hosts) {
		parts := strings.FieldsFunc(profile.EscapedPath(), func(char rune) bool { return char == '/' })
		if len(parts) > 0 && !slices.Contains([]string{"pin", "search", "resource", "today", "ideas"}, parts[0]) {
			return strings.TrimPrefix(parts[0], "@"), nil
		}
	}
	name := strings.TrimRight(strings.TrimPrefix(target, "@"), "/")
	if !usernameFormat.MatchString(name) {
		return "", apperr.New(400, "Invalid Pinterest username format")
	}
	return name, nil
}

// items asks for pins, which the API lists directly or as results.
func (s *Service) items(ctx context.Context, resource, handler, source string, parameters options) ([]item, error) {
	data, err := s.ask(ctx, resource, handler, source, parameters)
	if err != nil {
		return nil, err
	}
	var list []item
	var search struct{ Results []item }
	_ = json.Unmarshal(data, &list)
	_ = json.Unmarshal(data, &search)
	return append(list, search.Results...), nil
}

// ask returns the data that a resource of the API answers with. Callers decode
// it without looking at errors: what is missing or has another type than
// expected stays empty.
func (s *Service) ask(ctx context.Context, resource, handler, source string, parameters options) (json.RawMessage, error) {
	data, err := web.Encode(struct {
		Options options  `json:"options"`
		Context struct{} `json:"context"`
	}{Options: parameters})
	if err != nil {
		return nil, err
	}
	response, err := s.client.Do(ctx, netguard.Request{
		URL:    "https://www.pinterest.com/resource/" + resource + "/get/?" + netguard.Query("source_url", source, "data", string(data), "_", strconv.FormatInt(time.Now().UnixMilli(), 10)),
		Header: map[string]string{"User-Agent": userAgent, "X-Pinterest-Pws-Handler": handler},
	})
	if err != nil {
		return nil, err
	}
	var answer struct {
		Response struct{ Data json.RawMessage } `json:"resource_response"`
	}
	_ = json.Unmarshal(response.Body, &answer)
	return answer.Response.Data, nil
}

// appendTo adds the pin to pins if it has an id and a picture. author stands in
// for a missing one.
func (i item) appendTo(pins []result, image *picture, title, author string) []result {
	if i.ID == "" || image == nil || image.URL == "" {
		return pins
	}
	if owner := cmp.Or(i.NativeCreator, i.Pinner); owner != nil {
		author = cmp.Or(owner.FullName, owner.Username, author)
	}
	return append(pins, result{i.ID, title, []string{image.URL}, author, "https://pinterest.com/pin/" + i.ID})
}
