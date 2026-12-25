package rpg

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const secret = "trusted-server-secrettrusted-server-secret"

var (
	battle = strings.Repeat("d", 64)
	secure = "__Secure-hara_rpg=" + strings.Repeat("b", 64)
	local  = "hara_rpg_local=" + strings.Repeat("c", 64)
)

// fakeBot is the private API behind the gateway, with the requests it got.
type fakeBot struct {
	*httptest.Server
	requests []*http.Request
	bodies   []string
	answer   http.HandlerFunc
}

func newBot(t *testing.T) *fakeBot {
	upstream := &fakeBot{answer: func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, `{"profile":{"shards":1600}}`)
	}}
	upstream.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		upstream.requests, upstream.bodies = append(upstream.requests, r), append(upstream.bodies, string(body))
		upstream.answer(w, r)
	}))
	t.Cleanup(upstream.Close)
	return upstream
}

func (b *fakeBot) site() http.Handler {
	return web.NewServer(Group(Options{Upstream: b.URL, Secret: secret}))
}

func send(handler http.Handler, method, target, body string, headers ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i < len(headers); i += 2 {
		request.Header.Add(headers[i], headers[i+1])
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestForwardsOnlyApprovedHeaders(t *testing.T) {
	upstream := newBot(t)
	upstream.answer = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Private", "bot detail")
		w.Header().Add("Set-Cookie", secure+"; Path=/rpg/api; HttpOnly; Secure; SameSite=Lax")
		w.Header().Add("Set-Cookie", "unrelated=1")
		w.Header().Add("Set-Cookie", "hara_rpg_local=; Max-Age=0")
		_, _ = io.WriteString(w, `{"profile":{"shards":1600}}`)
	}
	response := send(upstream.site(), "POST", "/rpg/api/gacha/pulls", `{"request_id":"one-request","count":10,"banner_id":"fajar-v1"}`,
		"Origin", "https://game.example.com", "X-CSRF-Token", "csrf", "X-RPG-Gateway", "attacker-value",
		"Authorization", "private", "X-Forwarded-For", "8.8.8.8",
		"Cookie", "unrelated=private; "+secure, "Cookie", local+"; hara_rpg_local=short")

	if response.Code != 200 || response.Body.String() != `{"profile":{"shards":1600}}` {
		t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	for name, want := range map[string]string{
		"Set-Cookie":   secure + "; Path=/rpg/api; HttpOnly; Secure; SameSite=Lax|hara_rpg_local=; Max-Age=0",
		"Content-Type": "application/json; charset=utf-8", "Cache-Control": "no-store", "Referrer-Policy": "no-referrer",
		"X-Private": "", "Access-Control-Allow-Origin": "",
	} {
		if got := strings.Join(response.Header().Values(name), "|"); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if len(upstream.requests) != 1 {
		t.Fatalf("the bot got %d requests, want 1", len(upstream.requests))
	}
	request := upstream.requests[0]
	if request.Method != "POST" || request.RequestURI != "/rpg/api/gacha/pulls" ||
		upstream.bodies[0] != `{"request_id":"one-request","count":10,"banner_id":"fajar-v1"}` {
		t.Errorf("request = %s %s %s", request.Method, request.RequestURI, upstream.bodies[0])
	}
	want := http.Header{
		"Accept": {"application/json"}, "Accept-Language": {"*"}, "User-Agent": {"node"}, "Content-Type": {"application/json"},
		"X-Rpg-Gateway": {secret}, "X-Csrf-Token": {"csrf"}, "Origin": {"https://game.example.com"}, "Cookie": {secure + "; " + local},
	}
	for name, values := range request.Header {
		if name != "Accept-Encoding" && name != "Content-Length" && !slices.Equal(values, want[name]) {
			t.Errorf("the bot got %s: %v, want %v", name, values, want[name])
		}
	}
	for name := range want {
		if request.Header.Get(name) == "" {
			t.Errorf("the bot did not get %s", name)
		}
	}
}

func TestForwardsEveryEndpoint(t *testing.T) {
	upstream := newBot(t)
	site := upstream.site()
	for _, endpoint := range []string{
		"GET /profile", "GET /catalog", "GET /gacha/history",
		"POST /session/exchange", "POST /session/logout", "POST /characters/train", "POST /characters/awaken",
		"POST /equipment/buy", "POST /equipment/enhance", "POST /battles", "POST /gacha/pulls",
		"POST /battles/" + battle + "/actions", "POST /battles/" + battle + "/retreat",
		"PUT /party", "PUT /equipment/equip",
	} {
		method, path, _ := strings.Cut(endpoint, " ")
		body := `{"expected_revision":4}`
		if method == "GET" {
			body = ""
		}
		response := send(site, method, "/rpg/api"+path, body)
		if response.Code != 200 {
			t.Errorf("%s gave %d %s", endpoint, response.Code, response.Body)
			continue
		}
		last := len(upstream.requests) - 1
		if request := upstream.requests[last]; request.Method != method || request.RequestURI != "/rpg/api"+path || upstream.bodies[last] != body {
			t.Errorf("%s reached the bot as %s %s %s", endpoint, request.Method, request.RequestURI, upstream.bodies[last])
		}
	}
	// Express ignored the case of the prefix, but not of the rest.
	if response := send(site, "GET", "/RPG/Api/profile", ""); response.Code != 200 {
		t.Errorf("another case of the prefix gave %d", response.Code)
	}
}

func TestRefusesOtherEndpoints(t *testing.T) {
	upstream := newBot(t)
	site := upstream.site()
	for _, endpoint := range []string{
		"POST /rpg/api/signup", "POST /rpg/api/profile?url=http://evil.example", "POST /rpg/api/battles/not-an-id/actions",
		"GET /rpg/api", "GET /rpg/api/", "GET /rpg/api/profile?", "GET /rpg/api/profile?x=1", "GET /rpg/api/profile/", "GET /rpg/api/Profile",
		"GET /rpg/api/pro%66ile", "GET /rpg/api//profile", "GET /rpg/api/battles", "POST /rpg/api/profile", "HEAD /rpg/api/profile",
		"DELETE /rpg/api/party", "OPTIONS /rpg/api/profile", "POST /rpg/api/battles/" + battle + "/../actions",
	} {
		method, target, _ := strings.Cut(endpoint, " ")
		response := send(site, method, target, "")
		if response.Code != 404 || response.Body.String() != `{"error":{"code":"route_missing","message":"Endpoint RPG tidak ditemukan."}}` {
			t.Errorf("%s gave %d %s", endpoint, response.Code, response.Body)
		}
	}
	if len(upstream.requests) != 0 {
		t.Errorf("the bot got %d requests", len(upstream.requests))
	}
}

func TestStaysDisabledUntilConfigured(t *testing.T) {
	upstream := newBot(t)
	for _, options := range []Options{{}, {Upstream: upstream.URL}, {Secret: secret}} {
		for _, target := range []string{"/rpg/api/profile", "/rpg/api/signup"} {
			response := send(web.NewServer(Group(options)), "GET", target, "")
			if response.Code != 503 || response.Body.String() !=
				`{"error":{"code":"disabled","message":"RPG belum diaktifkan pada server. Hubungi pemilik bot."}}` {
				t.Errorf("%+v: %s gave %d %s", options, target, response.Code, response.Body)
			}
		}
	}
	if len(upstream.requests) != 0 {
		t.Errorf("the bot got %d requests", len(upstream.requests))
	}
}

func TestRequestBody(t *testing.T) {
	upstream := newBot(t)
	site := upstream.site()
	fill := func(size int) string { return `{"a":"` + strings.Repeat("a", size-8) + `"}` }
	for _, tt := range []struct {
		name, kind, body string
		status           int
		want             string // What the bot gets, or the answer when it gets nothing.
	}{
		{"nothing", "", "", 200, "{}"},
		{"an empty body", "application/json", "", 200, "{}"},
		{"another type", "text/plain", "x=1", 200, "{}"},
		{"a list", "application/json", " [1, 2] ", 200, "[1,2]"},
		{"16 KB", "application/json", fill(16 << 10), 200, fill(16 << 10)},
		{"more", "application/json", fill(16<<10 + 1), 413, `{"status":"fail","message":"Payload Too Large"}`},
		{"malformed", "application/json", `{"ticket":"private",}`, 400, `{"status":"fail","message":"Bad Request"}`},
	} {
		before := len(upstream.bodies)
		request := httptest.NewRequest("POST", "/rpg/api/battles", strings.NewReader(tt.body))
		request.Header.Set("Content-Type", tt.kind)
		response := httptest.NewRecorder()
		site.ServeHTTP(response, request)
		got := response.Body.String()
		if len(upstream.bodies) > before {
			got = upstream.bodies[before]
		}
		if response.Code != tt.status || got != tt.want {
			t.Errorf("%s: %d %.80s, want %d %.80s", tt.name, response.Code, got, tt.status, tt.want)
		}
	}
}

const unavailable = `{"error":{"code":"upstream_unavailable","message":"Koneksi ke bot terputus. ` +
	`Aksi mungkin sudah tersimpan; coba ulang dengan request yang sama."}}`

func TestUpstreamAnswers(t *testing.T) {
	upstream := newBot(t)
	site := upstream.site()
	for _, tt := range []struct {
		name, kind, body string
		status, want     int
	}{
		{"created", "application/json", `{"a":1}`, 201, 201},
		{"a refusal", "application/json; charset=utf-8", `{"error":{"code":"session_expired","message":"Masuk lagi."}}`, 401, 401},
		{"a busy bot", "application/json", `{"error":{}}`, 429, 429},
		{"a broken bot", "application/json", `{"error":{}}`, 500, 500},
		// Cloudflare would replace the body of these two.
		{"bad gateway", "application/json", `{"error":{}}`, 502, 503},
		{"gateway timeout", "application/json", `{"error":{}}`, 504, 503},
		{"2 MB", "application/json", `"` + strings.Repeat("a", 2<<20-2) + `"`, 200, 200},

		{"over 2 MB", "application/json", `"` + strings.Repeat("a", 2<<20-1) + `"`, 200, 0},
		{"a redirect", "application/json", `{}`, 302, 0},
		{"a page", "text/html", `{}`, 200, 0},
		{"no type", "", `{}`, 200, 0},
		{"half an answer", "application/json", `{"a":`, 200, 0},
		{"no answer", "application/json", ``, 200, 0},
		{"no content", "application/json", ``, 204, 0},
	} {
		upstream.answer = func(w http.ResponseWriter, _ *http.Request) {
			w.Header()["Content-Type"] = []string{tt.kind}
			w.Header().Set("Location", "/elsewhere")
			w.Header().Set("Set-Cookie", secure)
			w.WriteHeader(tt.status)
			_, _ = io.WriteString(w, tt.body)
		}
		status, body, cookie := tt.want, tt.body, secure
		if tt.want == 0 {
			status, body, cookie = 503, unavailable, ""
		}
		response := send(site, "GET", "/rpg/api/profile", "")
		if response.Code != status || response.Body.String() != body || response.Header().Get("Set-Cookie") != cookie {
			t.Errorf("%s: %d %.100s, want %d %.100s", tt.name, response.Code, response.Body, status, body)
		}
	}
}

func TestStoppedUpstream(t *testing.T) {
	upstream := newBot(t)
	upstream.Close()
	response := send(upstream.site(), "GET", "/rpg/api/profile", "")
	// The address of the bot must not leak.
	if response.Code != 503 || response.Body.String() != unavailable {
		t.Errorf("answer = %d %s", response.Code, response.Body)
	}
}

func TestClientLeaves(t *testing.T) {
	upstream := newBot(t)
	asked, left := make(chan struct{}), make(chan struct{})
	upstream.answer = func(_ http.ResponseWriter, r *http.Request) {
		close(asked)
		<-r.Context().Done()
		close(left)
	}
	ctx, leave := context.WithCancel(t.Context())
	go func() {
		<-asked
		leave()
	}()
	request := httptest.NewRequestWithContext(ctx, "GET", "/rpg/api/profile", nil)
	upstream.site().ServeHTTP(httptest.NewRecorder(), request)
	select {
	case <-left:
	case <-time.After(5 * time.Second):
		t.Error("the call to the bot goes on without a client")
	}
}

func TestRateLimit(t *testing.T) {
	site := newBot(t).site()
	for i := range 900 {
		response := send(site, "GET", "/rpg/api/signup", "")
		if response.Code != 404 || response.Header().Get("RateLimit-Policy") != "900;w=60" {
			t.Fatalf("request %d gave %d with %v", i+1, response.Code, response.Header())
		}
	}
	response := send(site, "GET", "/rpg/api/profile", "")
	if response.Code != 429 || !strings.HasPrefix(response.Header().Get("RateLimit"), "limit=900, remaining=0, reset=") ||
		response.Header().Get("Retry-After") == "" || !strings.Contains(response.Body.String(), "Too many requests, please try again later.") {
		t.Errorf("answer = %d %v %s", response.Code, response.Header(), response.Body)
	}
	if response := send(site, "GET", "/rpg/nothing", ""); response.Code != 404 || response.Header().Get("RateLimit") != "" {
		t.Errorf("the website shares the limit of the API: %d %v", response.Code, response.Header())
	}
}
