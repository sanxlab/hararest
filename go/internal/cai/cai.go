// Package cai talks to Character.AI characters.
package cai

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/sanxlab/hararest/go/internal/jobs"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

// Service speaks for one Character.AI account.
type Service struct {
	token    string
	queue    *jobs.Service
	rest     *rest
	realtime *realtime
}

// New makes the service. Without a token every endpoint answers 503.
func New(token string, queue *jobs.Service) *Service {
	return newService(token, queue, netguard.New())
}

func newService(token string, queue *jobs.Service, client *netguard.Client) *Service {
	rest := &rest{token: token, client: client}
	return &Service{token: token, queue: queue, rest: rest, realtime: newRealtime(rest)}
}

// Close fails waiting chats at once instead of holding the shutdown.
func (s *Service) Close() { s.realtime.stop(fail(unavailable, "client closed")) }

type startedChat struct {
	ID            string `json:"chatId"`
	CharacterName string `json:"characterName"`
	Greeting      string `json:"greeting"`
}

func (s *Service) startChat(ctx context.Context, characterID string) (any, error) {
	name, err := s.rest.characterName(ctx, characterID)
	if err != nil {
		return nil, err
	}
	chatID, greeting, err := s.realtime.createChat(ctx, characterID)
	return startedChat{chatID, name, greeting}, err
}

func (s *Service) sendMessage(ctx context.Context, chatID, characterID, text string) (any, error) {
	reply, err := s.realtime.sendMessage(ctx, chatID, characterID, text)
	return map[string]string{"reply": reply}, err
}

// Why Character.AI did not do what it was asked. Clients know these codes.
const (
	chatNotFound   = "chat_not_found"
	rateLimited    = "rate_limited"
	timeout        = "timeout"
	filtered       = "filtered"
	accountTrouble = "account"
	unavailable    = "unavailable"
)

// messages is what users read for each code.
var messages = map[string]string{
	chatNotFound:   "Obrolan tidak ditemukan di c.ai.",
	rateLimited:    "Karakter sedang sibuk melayani banyak orang. Coba lagi sebentar lagi.",
	timeout:        "Karakter tidak membalas tepat waktu. Coba kirim lagi.",
	filtered:       "Pesan ini ditolak filter c.ai. Coba kalimat lain.",
	accountTrouble: "Akun c.ai bot sedang bermasalah. Hubungi owner.",
	unavailable:    "c.ai sedang tidak tersedia. Coba lagi nanti.",
}

// failure carries a code for the client and a detail that only the log gets.
type failure struct{ code, detail string }

func (f *failure) Error() string { return f.detail }

func fail(code, format string, args ...any) error {
	return &failure{code, fmt.Sprintf(format, args...)}
}

// explain logs why something failed and returns the code for it.
func explain(err error) string {
	code, detail := unavailable, err.Error()
	if known, ok := errors.AsType[*failure](err); ok {
		code = known.code
	}
	slog.Warn("c.ai request failed", "code", code, "detail", detail[:min(len(detail), 500)])
	return code
}
