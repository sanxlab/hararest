package tiktok

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

var (
	country       = regexp.MustCompile(`^[A-Za-z]{2}$`)
	errUnexpected = errors.New("unexpected answer from TikWM")
)

func (s *Service) download(w http.ResponseWriter, r *http.Request) error {
	address := web.Query(r).Get("url")
	if address == "" {
		return apperr.New(400, "URL is required")
	}
	video, err := s.tikwm(r.Context(), "/", "url="+netguard.EncodeURIComponent(address))
	if err != nil {
		return failure("download", err)
	}
	return web.Success(w, r, newPost(video))
}

func (s *Service) trending(w http.ResponseWriter, r *http.Request) error {
	region := cmp.Or(web.Query(r).Get("region"), "US")
	if !country.MatchString(region) {
		return apperr.New(400, "Region must be a two-letter country code.")
	}
	videos, err := s.tikwm(r.Context(), "/feed/list", "region="+strings.ToUpper(region))
	if err != nil {
		return failure("trending", err)
	}
	posts, err := newPosts(videos)
	if err != nil {
		return failure("trending", err)
	}
	return web.Success(w, r, posts)
}

func (s *Service) search(w http.ResponseWriter, r *http.Request) error {
	params := web.Query(r)
	query, cursor := params.Get("query"), params.Get("cursor")
	if query == "" {
		return apperr.New(400, "Query is required")
	}
	form := "keywords=" + netguard.EncodeURIComponent(query) + "&count=15"
	if cursor != "" {
		form += "&cursor=" + netguard.EncodeURIComponent(cursor)
	}
	data, err := s.tikwm(r.Context(), "/feed/search", form)
	// TikWM lets only browsers through to some endpoints. We do not try to pass that check.
	if refused, ok := errors.AsType[*netguard.StatusError](err); ok && refused.Header.Get("Cf-Mitigated") == "challenge" {
		return apperr.New(503, "Pencarian TikTok sedang tidak tersedia karena penyedia datanya menolak akses otomatis.")
	} else if err != nil {
		return failure("search", err)
	}
	page := asObject(data)
	posts, err := newPosts(page["videos"])
	if err != nil {
		return failure("search", err)
	}
	return web.Success(w, r, feed{Lists: posts, NextID: page.value("cursor"), Next: page.value("hasMore")})
}

// tikwm sends a form to TikWM and returns the data in its answer.
func (s *Service) tikwm(ctx context.Context, path, form string) (any, error) {
	response, err := s.client.Do(ctx, netguard.Request{
		Method: http.MethodPost, URL: "https://www.tikwm.com/api" + path, Body: []byte(form), Timeout: 30 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	var answer struct {
		Code *float64
		Data json.RawMessage
	}
	if err := response.JSON(&answer); err != nil {
		return nil, err
	}
	if answer.Code == nil || *answer.Code != 0 {
		return nil, errUnexpected
	}
	var data any
	decoder := json.NewDecoder(bytes.NewReader(answer.Data))
	decoder.UseNumber() // Large numbers keep all their digits.
	if err := decoder.Decode(&data); err != nil || data == nil {
		return nil, errUnexpected
	}
	return data, nil
}

// failure tells the client no more about the cause than its status.
func failure(operation string, err error) error {
	reason := ""
	if status := netguard.StatusOf(err); status != 0 {
		reason = fmt.Sprintf(" (HTTP %d)", status)
	}
	return apperr.Newf(502, "TikTok %s request failed%s.", operation, reason)
}

type object map[string]any

// asObject is value itself, or an object without fields when it is something else.
func asObject(value any) object {
	fields, _ := value.(map[string]any)
	return fields
}

// value is nil only for a field that is missing.
func (o object) value(name string) any {
	value, exists := o[name]
	if exists && value == nil {
		return null
	}
	return value
}

func newPosts(list any) ([]post, error) {
	videos, ok := list.([]any)
	if !ok {
		return nil, errUnexpected
	}
	posts := make([]post, len(videos))
	for i, video := range videos {
		if video == nil {
			return nil, errUnexpected
		}
		posts[i] = newPost(video)
	}
	return posts, nil
}

func newPost(value any) post {
	video := asObject(value)
	song, owner := asObject(video["music_info"]), asObject(video["author"])
	result := post{
		ID:       firstID(video["id"], video["video_id"]),
		Region:   video.value("region"),
		Title:    video.value("title"),
		Cover:    video.value("cover"),
		Duration: video.value("duration"),
		Size:     video.value("size"),
		Video:    video.value("play"),
		Music:    video.value("music"),
		MusicInfo: music{
			ID:       cmp.Or[any](song["id"], ""),
			Name:     cmp.Or[any](song["title"], ""),
			Cover:    cmp.Or[any](song["cover"], ""),
			Author:   cmp.Or[any](song["author"], ""),
			Duration: cmp.Or[any](song["duration"], 0),
		},
		Played:   video.value("play_count"),
		Comments: video.value("comment_count"),
		Share:    video.value("share_count"),
		Download: video.value("download_count"),
		Uploaded: video.value("create_time"),
		Author: author{
			ID:       cmp.Or[any](owner["id"], ""),
			Username: cmp.Or[any](owner["unique_id"], ""),
			Nickname: cmp.Or[any](owner["nickname"], ""),
			Avatar:   cmp.Or[any](owner["avatar"], ""),
		},
	}
	if images, _ := video["images"].([]any); len(images) > 0 {
		result.Video, result.Images = null, images // The link to play is only the song of an album.
	}
	return result
}

func firstID(candidates ...any) any {
	for _, id := range candidates {
		switch id {
		case nil, "", false, json.Number("0"):
		default:
			return id
		}
	}
	return ""
}
