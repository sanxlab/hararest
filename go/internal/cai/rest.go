package cai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/netguard"
)

const (
	website = "https://character.ai"
	api     = "https://neo.character.ai"
	// The home feed of the website. A search without a query finds nothing, so
	// this is the list of popular characters.
	feed      = "https://feed.api.character.ai"
	userAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"

	requestTimeout = 15 * time.Second
	maxBytes       = 5 << 20
)

// rest is the part of Character.AI that answers ordinary requests.
type rest struct {
	token  string
	client *netguard.Client
}

type account struct{ id, name string }

func (c *rest) account(ctx context.Context) (account, error) {
	body, err := c.call(ctx, http.MethodGet, api+"/user/", nil)
	if err != nil {
		return account{}, err
	}
	user := at(body, "user", "user")
	id := written(first(at(user, "id"), at(body, "user", "id"), at(body, "user", "user_id")))
	if id == "" {
		return account{}, fail(accountTrouble, "account id missing from /user/")
	}
	return account{id: id, name: cmp.Or(text(at(user, "name")), text(at(user, "username")), "user")}, nil
}

type character struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Title        string  `json:"title"`
	Author       string  `json:"author"`
	Interactions float64 `json:"interactions"`
}

func (c *rest) search(ctx context.Context, query string, limit int) ([]character, error) {
	var found []any
	if query != "" {
		body, err := c.call(ctx, http.MethodGet, api+"/search/v1/character?"+netguard.Query("query", query), nil)
		if err != nil {
			return nil, err
		}
		found, _ = at(body, "characters").([]any)
	} else {
		body, err := c.call(ctx, http.MethodPost, feed+"/api/feed/recommended", struct {
			PageSize int `json:"page_size"`
			Options  any `json:"options"`
		}{maxCharacters, map[string]any{"component_types": []int{3, 7, 8, 9, 10, 11}}})
		if err != nil {
			return nil, err
		}
		contents, _ := at(body, "contents").([]any)
		for _, item := range contents {
			if member := at(item, "character_item"); member != nil {
				found = append(found, member)
			}
		}
	}
	characters := []character{}
	for _, item := range found[:min(limit, len(found))] {
		person := character{
			ID:           text(at(item, "external_id")),
			Name:         cmp.Or(text(at(item, "participant__name")), text(at(item, "name"))),
			Title:        text(at(item, "title")),
			Author:       cmp.Or(text(at(item, "user__username")), text(at(item, "author_info", "username"))),
			Interactions: number(first(at(item, "participant__num_interactions"), at(item, "num_interactions"))),
		}
		if person.ID != "" && person.Name != "" {
			characters = append(characters, person)
		}
	}
	return characters, nil
}

func (c *rest) characterName(ctx context.Context, id string) (string, error) {
	body, err := c.call(ctx, http.MethodPost, api+"/character/v1/get_character_info", map[string]string{"external_id": id})
	if err != nil {
		return "", err
	}
	character := at(body, "character")
	if several, ok := character.([]any); ok && len(several) > 0 {
		character = several[0]
	}
	name := text(at(character, "name"))
	if name == "" {
		return "", fail(unavailable, "character name missing")
	}
	return name, nil
}

// call sends one request and reads the JSON it is answered with. One network
// error is forgiven.
func (c *rest) call(ctx context.Context, method, address string, payload any) (any, error) {
	request := netguard.Request{Method: method, URL: address, Header: map[string]string{
		"Accept": "application/json", "Accept-Language": "*", "Content-Type": "application/json",
		"Authorization": "Token " + c.token, "User-Agent": userAgent, "Origin": website, "Referer": website + "/",
	}}
	if payload != nil {
		request.Body, _ = json.Marshal(payload) // Plain values never fail.
	}
	value, err := c.try(ctx, request)
	if _, answered := errors.AsType[*failure](err); err != nil && !answered {
		value, err = c.try(ctx, request)
	}
	return value, err
}

func (c *rest) try(ctx context.Context, request netguard.Request) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	what := request.Method + " " + request.URL
	response, err := c.client.Open(ctx, request)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fail(timeout, "%s timed out", what)
	} else if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	switch status := response.StatusCode; {
	case status == 401 || status == 403:
		return nil, fail(accountTrouble, "%s: HTTP %d", what, status)
	case status == 429:
		return nil, fail(rateLimited, "%s: HTTP 429", what)
	case status < 200 || status > 299:
		return nil, fail(unavailable, "%s: HTTP %d", what, status)
	}
	body, err := netguard.ReadLimited(response, maxBytes)
	if err != nil {
		return nil, fail(unavailable, "%s: %v", what, err)
	}
	value, err := decode(body)
	if err != nil {
		return nil, fail(unavailable, "%s: invalid JSON", what)
	}
	return value, nil
}

// number reads a count that may be a text; 0 when it is neither.
func number(value any) float64 {
	count, err := strconv.ParseFloat(strings.TrimSpace(written(value)), 64)
	if err != nil || math.IsNaN(count) || math.IsInf(count, 0) {
		return 0
	}
	return count
}
