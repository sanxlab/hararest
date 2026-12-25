package rpg

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

const (
	maxRequestBytes = 16 << 10
	maxAnswerBytes  = 2 << 20
	botTimeout      = 12 * time.Second
)

var (
	endpoint = regexp.MustCompile(`^(?:GET /(?:profile|catalog|gacha/history)` +
		`|POST /(?:session/(?:exchange|logout)|characters/(?:train|awaken)|equipment/(?:buy|enhance)|gacha/pulls` +
		`|battles(?:/[a-f0-9]{64}/(?:actions|retreat))?)` +
		`|PUT /(?:party|equipment/equip))$`)
	// What a browser may send, and what the bot may set.
	session    = regexp.MustCompile(`^(?:__Secure-hara_rpg|hara_rpg_local)=[a-f0-9]{64}$`)
	newSession = regexp.MustCompile(`^(?:__Secure-hara_rpg|hara_rpg_local)=`)
)

// bot is the private API that keeps the game. It believes whoever shows the
// secret, so only known endpoints and the headers of a session reach it.
type bot struct {
	address, secret string
	client          *http.Client
}

// gateway answers everything below /rpg/api.
func gateway(options Options) web.Middleware {
	game := &bot{address: strings.TrimSuffix(options.Upstream, "/"), secret: options.Secret, client: &http.Client{
		// The bot closes connections after 60 idle seconds. Give them up long
		// before, so no action is sent on one that is just closing.
		Transport:     &http.Transport{MaxIdleConnsPerHost: 64, IdleConnTimeout: 15 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	limit := web.RateLimit{
		Max: 900, Window: time.Minute, Message: "Too many requests, please try again later.", Clients: options.Clients, Combined: true,
	}.Middleware()
	answer := limit(limitBody(web.JSONBody(game.serve)))
	return func(next web.Handler) web.Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if path := strings.ToLower(r.URL.EscapedPath()); path == "/rpg/api" || strings.HasPrefix(path, "/rpg/api/") {
				return answer(w, r)
			}
			return next(w, r)
		}
	}
}

func limitBody(next web.Handler) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
		return next(w, r)
	}
}

func (b *bot) serve(w http.ResponseWriter, r *http.Request) error {
	if b.address == "" || b.secret == "" {
		return refuse(w, r, http.StatusServiceUnavailable, "disabled", "RPG belum diaktifkan pada server. Hubungi pemilik bot.")
	}
	path := r.URL.EscapedPath()[len("/rpg/api"):]
	if !endpoint.MatchString(r.Method+" "+path) || r.URL.RawQuery != "" || r.URL.ForceQuery {
		return refuse(w, r, http.StatusNotFound, "route_missing", "Endpoint RPG tidak ditemukan.")
	}
	answer, body, err := b.ask(r, path)
	if err != nil {
		return refuse(w, r, http.StatusServiceUnavailable, "upstream_unavailable",
			"Koneksi ke bot terputus. Aksi mungkin sudah tersimpan; coba ulang dengan request yang sama.")
	}
	for _, cookie := range answer.Header.Values("Set-Cookie") {
		if newSession.MatchString(cookie) {
			w.Header().Add("Set-Cookie", cookie)
		}
	}
	status := answer.StatusCode
	if status == http.StatusBadGateway || status == http.StatusGatewayTimeout {
		status = http.StatusServiceUnavailable // Cloudflare would replace the body of those.
	}
	return web.Send(w, r, status, "application/json; charset=utf-8", body)
}

// ask passes a request on. The answer must be JSON.
func (b *bot) ask(r *http.Request, path string) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(r.Context(), botTimeout)
	defer cancel()
	var content bytes.Buffer
	if r.Method != http.MethodGet {
		if err := json.Compact(&content, []byte(cmp.Or(string(web.Body(r)), "{}"))); err != nil {
			return nil, nil, err
		}
	}
	request, err := http.NewRequestWithContext(ctx, r.Method, b.address+"/rpg/api"+path, &content)
	if err != nil {
		return nil, nil, err
	}
	b.setHeaders(request.Header, r.Header)
	if r.Method != http.MethodGet {
		request.Header.Set("Content-Type", "application/json")
	}
	answer, err := b.client.Do(request)
	if err != nil {
		return nil, nil, err
	}
	defer answer.Body.Close()
	if answer.StatusCode/100 == 3 || !strings.HasPrefix(answer.Header.Get("Content-Type"), "application/json") {
		return nil, nil, errors.New("unexpected answer from the bot")
	}
	body, err := netguard.ReadLimited(answer, maxAnswerBytes)
	if err != nil {
		return nil, nil, err
	}
	if !json.Valid(body) {
		return nil, nil, errors.New("incomplete answer from the bot")
	}
	return answer, body, nil
}

func (b *bot) setHeaders(header, client http.Header) {
	header.Set("X-RPG-Gateway", b.secret)
	header.Set("Accept", "application/json")
	header.Set("Accept-Language", "*")
	header.Set("User-Agent", "node")
	var cookies []string
	for part := range strings.SplitSeq(strings.Join(client.Values("Cookie"), ";"), ";") {
		if part = strings.TrimSpace(part); session.MatchString(part) {
			cookies = append(cookies, part)
		}
	}
	if len(cookies) > 0 {
		header.Set("Cookie", strings.Join(cookies, "; "))
	}
	for _, name := range []string{"Origin", "X-CSRF-Token"} {
		if value := strings.Join(client.Values(name), ", "); value != "" {
			header.Set(name, value)
		}
	}
}

func refuse(w http.ResponseWriter, r *http.Request, status int, code, message string) error {
	type reason struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	return web.JSON(w, r, status, struct {
		Error reason `json:"error"`
	}{reason{code, message}})
}
