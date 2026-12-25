package cai

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/jobs"
	"github.com/sanxlab/hararest/go/internal/web"
)

const (
	maxQuery      = 100
	maxCharacters = 10
	maxText       = 2000
)

var (
	characterIDFormat = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	chatIDFormat      = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// Routes are the endpoints below /api/cai.
func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Method: "GET", Path: "/characters", Handler: s.configured(s.listCharacters)},
		{Method: "POST", Path: "/chats", Handler: s.configured(s.postChat)},
		{Method: "POST", Path: "/chats/{id}/messages", Handler: s.configured(s.postMessage)},
	}
}

func (s *Service) configured(next web.Handler) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		if s.token == "" {
			return apperr.New(503, "Fitur c.ai belum dikonfigurasi.")
		}
		return next(w, r)
	}
}

func (s *Service) listCharacters(w http.ResponseWriter, r *http.Request) error {
	params := web.Query(r)
	query := strings.TrimSpace(only(params, "q"))
	if web.Length(query) > maxQuery {
		return apperr.Newf(400, "q maksimal %d karakter.", maxQuery)
	}
	limit := float64(maxCharacters)
	if params.Has("limit") {
		limit, _ = strconv.ParseFloat(strings.TrimSpace(only(params, "limit")), 64) // 0 when it is no number.
	}
	if !(limit >= 1 && limit <= maxCharacters) || limit != math.Trunc(limit) {
		return apperr.Newf(400, "limit harus 1 sampai %d.", maxCharacters)
	}
	characters, err := s.rest.search(r.Context(), query, int(limit))
	if err != nil {
		code := explain(err)
		if code == rateLimited {
			return apperr.New(429, messages[code])
		}
		return apperr.New(503, messages[code])
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.Success(w, r, struct {
		Characters []character `json:"characters"`
	}{characters})
}

// only is the value of a parameter, or "" when it was sent more than once.
func only(params web.Params, name string) (value string) {
	sent := 0
	for _, param := range params {
		if param.Name == name {
			sent++
			value = param.Value
		}
	}
	if sent > 1 {
		return ""
	}
	return value
}

func (s *Service) postChat(w http.ResponseWriter, r *http.Request) error {
	characterID, err := characterIn(fields(r))
	if err != nil {
		return err
	}
	return s.accept(w, r, "cai chat "+characterID, func(ctx context.Context) (any, error) {
		return s.startChat(ctx, characterID)
	})
}

func (s *Service) postMessage(w http.ResponseWriter, r *http.Request) error {
	if r.Header.Get("Idempotency-Key") == "" {
		return apperr.New(400, "Idempotency-Key wajib diisi.")
	}
	chatID := r.PathValue("id")
	if !chatIDFormat.MatchString(chatID) {
		return apperr.New(400, "chatId tidak valid.")
	}
	body := fields(r)
	characterID, err := characterIn(body)
	if err != nil {
		return err
	}
	text := text(body["text"])
	if text == "" || web.Length(text) > maxText {
		return apperr.Newf(400, "text harus 1 sampai %d karakter.", maxText)
	}
	return s.accept(w, r, fmt.Sprintf("cai message %s %s %q", chatID, characterID, text), func(ctx context.Context) (any, error) {
		return s.sendMessage(ctx, chatID, characterID, text)
	})
}

// fields are the members of the JSON object a client sent, if it sent one.
func fields(r *http.Request) map[string]any {
	var body map[string]any
	_ = json.Unmarshal(web.Body(r), &body)
	return body
}

func characterIn(body map[string]any) (string, error) {
	id, _ := body["characterId"].(string)
	if !characterIDFormat.MatchString(id) {
		return "", apperr.New(400, "characterId tidak valid.")
	}
	return id, nil
}

type outcome struct {
	OK      bool   `json:"ok"`
	Value   any    `json:"value,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// accept runs work as a job. A refusal of Character.AI is a result as well:
// the client has to tell its codes apart, so the job does not fail.
func (s *Service) accept(w http.ResponseWriter, r *http.Request, fingerprint string, work func(context.Context) (any, error)) error {
	job, err := s.queue.Submit(fingerprint, func(ctx context.Context) (jobs.Result, error) {
		value, err := work(ctx)
		if err != nil {
			code := explain(err)
			return jobs.Data{Value: outcome{Code: code, Message: messages[code]}}, nil
		}
		return jobs.Data{Value: outcome{OK: true, Value: value}}, nil
	}, jobs.InLane(jobs.CAI), jobs.WithKey(r.Header.Get("Idempotency-Key")))
	if err != nil {
		return err
	}
	return jobs.Accepted(w, r, jobs.CAI, job)
}
