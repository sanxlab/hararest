// Package tiktok reads TikTok posts and profiles.
package tiktok

import (
	"encoding/json"
	"errors"

	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// Service answers the endpoints below /api/tiktok.
type Service struct {
	client    *netguard.Client
	ytdlp     string
	processes *limiter.Limiter
}

// New returns a service that runs the program ytdlp within the limits of
// processes.
func New(client *netguard.Client, ytdlp string, processes *limiter.Limiter) *Service {
	return &Service{client: client, ytdlp: ytdlp, processes: processes}
}

// Routes are the endpoints below /api/tiktok.
func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Method: "GET", Path: "/download", Handler: s.download},
		{Method: "GET", Path: "/trending", Handler: s.trending},
		{Method: "GET", Path: "/user", Handler: s.user},
		{Method: "GET", Path: "/search", Handler: s.search},
	}
}

// post is one TikTok post. What TikWM says about it is passed on with its type,
// and what it does not say (nil) is left out.
type post struct {
	ID        any    `json:"id"`
	Region    any    `json:"region,omitzero"`
	Title     any    `json:"title,omitzero"`
	Cover     any    `json:"cover,omitzero"`
	Duration  any    `json:"duration,omitzero"`
	Size      any    `json:"size,omitzero"`
	Video     any    `json:"video,omitzero"`
	Images    any    `json:"images"`
	Music     any    `json:"music,omitzero"`
	MusicInfo music  `json:"musicInfo"`
	Played    any    `json:"played,omitzero"`
	Comments  any    `json:"comments,omitzero"`
	Share     any    `json:"share,omitzero"`
	Download  any    `json:"download,omitzero"`
	Uploaded  any    `json:"uploaded,omitzero"`
	Author    author `json:"author"`
}

type music struct {
	ID       any `json:"id"`
	Name     any `json:"name"`
	Cover    any `json:"cover"`
	Author   any `json:"author"`
	Duration any `json:"duration"`
}

type author struct {
	ID       any `json:"id"`
	Username any `json:"username"`
	Nickname any `json:"nickname"`
	Avatar   any `json:"avatar"`
}

type feed struct {
	Lists  []post `json:"lists"`
	NextID any    `json:"nextId,omitzero"`
	Next   any    `json:"next,omitzero"`
}

// null is a value that is there but empty, unlike nil.
var null = json.RawMessage("null")

// decode reads JSON and skips values of an unexpected type, so that one change
// at TikTok does not hide everything else.
func decode(data []byte, target any) error {
	err := json.Unmarshal(data, target)
	if _, mismatch := errors.AsType[*json.UnmarshalTypeError](err); mismatch {
		return nil
	}
	return err
}
