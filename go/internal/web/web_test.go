package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/clientip"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// send runs one request through handler and returns the answer.
func send(handler http.Handler, method, target string, headers map[string]string, body ...byte) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, bytes.NewReader(body))
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func only(handler Handler, use ...Middleware) http.Handler {
	return NewServer(Group{Prefix: "/", Use: use, Routes: []Route{{"GET", "/", handler}, {"POST", "/", handler}}})
}

func ok(w http.ResponseWriter, r *http.Request) error { return Success(w, r, "ok") }

func message(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct{ Message string }
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", response.Body, err)
	}
	return body.Message
}

func TestRouting(t *testing.T) {
	var order []string
	mark := func(name string) Middleware {
		return func(next Handler) Handler {
			return func(w http.ResponseWriter, r *http.Request) error {
				order = append(order, name)
				return next(w, r)
			}
		}
	}
	echo := func(name string) Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			return Success(w, r, name+r.PathValue("id"))
		}
	}
	server := NewServer(
		Group{Prefix: "/", Use: []Middleware{mark("all")}, Routes: []Route{{"GET", "/", echo("root")}}},
		Group{Prefix: "/api/jobs", Use: []Middleware{mark("jobs")}, Routes: []Route{
			{"GET", "/{id}", echo("job ")}, {"GET", "/{id}/file", echo("file ")},
		}},
		// Routes with checks of their own come before the rest of their group.
		Group{Prefix: "/api/shop", Use: []Middleware{mark("shop jobs")}, Routes: []Route{{"POST", "/jobs", echo("create")}}},
		Group{Prefix: "/api/shop", Use: []Middleware{mark("shop"), mark("limit")}, Routes: []Route{
			{"GET", "/", echo("shop")}, {"GET", "/list", echo("list")}, {"POST", "/list", echo("add")},
		}},
	)
	for _, tt := range []struct {
		method, target string
		status         int
		body, order    string
	}{
		{"GET", "/", 200, `"root"`, "all"},
		{"GET", "/api/shop", 200, `"shop"`, "shop limit"},
		{"GET", "/API/Shop/List/?q=1", 200, `"list"`, "shop limit"},
		{"HEAD", "/api/shop/list", 200, `"list"`, "shop limit"},
		{"POST", "/api/shop/list", 200, `"add"`, "shop limit"},
		{"DELETE", "/api/shop/list", 404, "Can't find /api/shop/list on this server!", "shop limit"},
		{"GET", "/api/shop/list/more?x=1", 404, "Can't find /api/shop/list/more?x=1 on this server!", "shop limit"},
		{"POST", "/api/shop/jobs", 200, `"create"`, "shop jobs"},
		{"GET", "/api/shop/jobs", 404, "Can't find /api/shop/jobs on this server!", "shop limit"},
		{"GET", "/api/shopping", 404, "Can't find /api/shopping on this server!", "all"},
		{"GET", "/api/jobs/AbC", 200, `"job AbC"`, "jobs"},
		{"GET", "/api/jobs/a%20b/file", 200, `"file a b"`, "jobs"},
		{"GET", "/api/jobs/a/other", 404, "Can't find /api/jobs/a/other on this server!", "jobs"},
	} {
		order = nil
		response := send(server, tt.method, tt.target, nil)
		if response.Code != tt.status || !strings.Contains(response.Body.String(), tt.body) {
			t.Errorf("%s %s = %d %s, want %d with %s", tt.method, tt.target, response.Code, response.Body, tt.status, tt.body)
		}
		if got := strings.Join(order, " "); got != tt.order {
			t.Errorf("%s %s ran %q, want %q", tt.method, tt.target, got, tt.order)
		}
	}
}

func TestJSONAnswers(t *testing.T) {
	server := only(func(w http.ResponseWriter, r *http.Request) error {
		return Success(w, r, map[string]any{"text": "<a & b>"})
	})
	response := send(server, "GET", "/", nil)
	if got, want := response.Body.String(), `{"status":"success","data":{"text":"<a & b>"}}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	header := response.Result().Header
	if header.Get("Content-Type") != "application/json; charset=utf-8" || header.Get("Content-Length") != "46" {
		t.Errorf("headers = %v", header)
	}
	tag := header.Get("ETag")
	if again := send(server, "GET", "/", map[string]string{"If-None-Match": tag}); tag == "" || again.Code != 304 || again.Body.Len() != 0 {
		t.Errorf("a known answer gave %d with %d bytes for ETag %q", again.Code, again.Body.Len(), tag)
	}
}

// The tag must match the one the Node server sends, so caches survive a switch.
func TestETagMatchesExpress(t *testing.T) {
	if got, want := entityTag([]byte(`{"status":"fail","message":"Bad Request"}`)), `W/"29-gYMLbocarLhi7T7X91LJ5asnV7I"`; got != want {
		t.Errorf("entityTag() = %s, want %s", got, want)
	}
}

func TestErrorAnswers(t *testing.T) {
	for name, tt := range map[string]struct {
		err    error
		status int
		body   string
	}{
		"internal details":    {errors.New("ENOENT /private/cookies.txt"), 500, `{"status":"error","message":"Internal Server Error"}`},
		"validation":          {apperr.New(400, "URL is required."), 400, `{"status":"fail","message":"URL is required."}`},
		"busy":                {apperr.New(503, "The player is full."), 503, `{"status":"error","message":"The player is full."}`},
		"upstream failure":    {apperr.New(502, "Ditolak."), 503, `{"status":"error","message":"Ditolak."}`},
		"upstream timeout":    {apperr.New(504, "Terlalu lama."), 503, `{"status":"error","message":"Terlalu lama."}`},
		"own message for 500": {apperr.New(500, "secret-value"), 500, `{"status":"error","message":"Internal Server Error"}`},
	} {
		t.Run(name, func(t *testing.T) {
			response := send(only(func(http.ResponseWriter, *http.Request) error { return tt.err }), "GET", "/", nil)
			if response.Code != tt.status || response.Body.String() != tt.body {
				t.Errorf("got %d %s, want %d %s", response.Code, response.Body, tt.status, tt.body)
			}
		})
	}
}

func TestPanicBecomesAnInternalError(t *testing.T) {
	response := send(only(func(http.ResponseWriter, *http.Request) error { panic("boom") }), "GET", "/", nil)
	if response.Code != 500 || strings.Contains(response.Body.String(), "boom") {
		t.Errorf("got %d %s", response.Code, response.Body)
	}
}

func TestSecurityHeaders(t *testing.T) {
	header := send(only(ok, SecurityHeaders), "GET", "/", nil).Result().Header
	for name, want := range map[string]string{
		"X-Content-Type-Options": "nosniff", "X-Frame-Options": "SAMEORIGIN", "Referrer-Policy": "no-referrer",
		"Strict-Transport-Security": "max-age=31536000; includeSubDomains",
	} {
		if got := header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if !strings.HasPrefix(header.Get("Content-Security-Policy"), "default-src 'self';") {
		t.Errorf("Content-Security-Policy = %q", header.Get("Content-Security-Policy"))
	}
	for name := range header {
		if strings.HasPrefix(name, "Access-Control-") {
			t.Errorf("%s lets another website read answers", name)
		}
	}
}

func TestAPIKey(t *testing.T) {
	key, next := strings.Repeat("k", 40), strings.Repeat("n", 48)
	open, closed := only(ok, APIKey(nil)), only(ok, APIKey([]string{key, next}))
	if response := send(open, "GET", "/", nil); response.Code != 200 {
		t.Errorf("without configured keys: %d", response.Code)
	}
	for provided, status := range map[string]int{key: 200, next: 200, "": 401, strings.Repeat("x", 40): 401, key[:39]: 401, key + ", " + key: 401} {
		if response := send(closed, "GET", "/", map[string]string{"X-API-Key": provided}); response.Code != status {
			t.Errorf("key %.4q… gave %d, want %d", provided, response.Code, status)
		}
	}
	response := send(closed, "GET", "/?api_key="+key, nil)
	if response.Code != 401 || message(t, response) != "API key tidak valid atau tidak ada." {
		t.Errorf("a key in the address gave %d %s", response.Code, response.Body)
	}
}

func TestCloudflareOnly(t *testing.T) {
	secret, next := strings.Repeat("a", 64), strings.Repeat("b", 64)
	guard := func(enabled bool, secrets ...string) http.Handler {
		routes := []Route{{"GET", "/", ok}, {"GET", "/health", ok}, {"GET", "/api/thing", ok}}
		check := OriginCheck{Enabled: enabled, Secrets: secrets, Clients: clientip.Resolver(1)}
		return NewServer(Group{Prefix: "/", Use: []Middleware{CloudflareOnly(check)}, Routes: routes})
	}
	through := func(edge, secret string) map[string]string {
		return map[string]string{"X-Forwarded-For": "198.51.100.7, " + edge, "CF-Connecting-IP": "198.51.100.7", "X-Origin-Secret": secret}
	}
	direct := func(secret string) map[string]string {
		return map[string]string{"X-Forwarded-For": "8.8.4.4", "CF-Connecting-IP": "198.51.100.7", "X-Origin-Secret": secret}
	}
	for name, tt := range map[string]struct {
		server  http.Handler
		target  string
		headers map[string]string
		status  int
	}{
		"through an IPv4 edge":               {guard(true), "/api/thing", through("172.64.1.2", ""), 200},
		"through an IPv6 edge":               {guard(true), "/api/thing", through("2606:4700::6810:1", ""), 200},
		"direct":                             {guard(true), "/api/thing", direct(""), 403},
		"direct to the root":                 {guard(true), "/", direct(""), 403},
		"direct with a forged hop":           {guard(true), "/api/thing", map[string]string{"X-Forwarded-For": "172.64.1.2, 8.8.4.4"}, 403},
		"direct health check":                {guard(true, secret), "/health", direct(""), 200},
		"disabled":                           {guard(false, secret), "/api/thing", direct(""), 200},
		"with the secret":                    {guard(true, secret), "/api/thing", through("172.64.1.2", secret), 200},
		"with the next secret":               {guard(true, secret, next), "/api/thing", through("172.64.1.2", next), 200},
		"another zone without a secret":      {guard(true, secret), "/api/thing", through("172.64.1.2", ""), 403},
		"another zone with a wrong secret":   {guard(true, secret), "/", through("172.64.1.2", next), 403},
		"another zone with half the secret":  {guard(true, secret), "/", through("172.64.1.2", secret[:32]), 403},
		"another zone with a doubled secret": {guard(true, secret), "/", through("172.64.1.2", secret+", "+secret), 403},
		"direct with the secret":             {guard(true, secret), "/api/thing", direct(secret), 403},
	} {
		response := send(tt.server, "GET", tt.target, tt.headers)
		if response.Code != tt.status || strings.Contains(response.Body.String(), secret) {
			t.Errorf("%s: %d %s, want %d", name, response.Code, response.Body, tt.status)
		}
	}
}

func TestRateLimit(t *testing.T) {
	now := time.Unix(1000, 0)
	limit := RateLimit{Max: 2, Window: time.Minute, Message: "Terlalu sering.", Clients: clientip.Resolver(1), now: func() time.Time { return now }}
	server := only(ok, limit.Middleware())
	get := func(client string) *httptest.ResponseRecorder {
		return send(server, "GET", "/", map[string]string{"X-Forwarded-For": client})
	}
	if header := get("9.9.9.9").Result().Header; header.Get("RateLimit-Policy") != "2;w=60" || header.Get("RateLimit-Limit") != "2" ||
		header.Get("RateLimit-Remaining") != "1" || header.Get("RateLimit-Reset") != "60" {
		t.Errorf("headers = %v", header)
	}
	now = now.Add(20 * time.Second)
	get("9.9.9.9")
	refused := get("9.9.9.9")
	if refused.Code != 429 || refused.Body.String() != `{"status":"fail","message":"Terlalu sering."}` ||
		refused.Header().Get("Retry-After") != "40" || refused.Header().Get("RateLimit-Remaining") != "0" {
		t.Errorf("over the limit: %d %s %v", refused.Code, refused.Body, refused.Header())
	}
	if other := get("8.8.8.8"); other.Code != 200 {
		t.Errorf("another client gave %d", other.Code)
	}
	now = now.Add(40 * time.Second)
	if later := get("9.9.9.9"); later.Code != 200 {
		t.Errorf("a new minute gave %d", later.Code)
	}
}

func TestQuery(t *testing.T) {
	request := httptest.NewRequest("GET", "/?q=a+b%20c&bad=%zz%41&twice=1&twice=2&empty=&bare&é=ü", nil)
	query := Query(request)
	for name, want := range map[string]string{"q": "a b c", "bad": "%zzA", "empty": "", "bare": "", "é": "ü", "missing": ""} {
		if got := query.Get(name); got != want {
			t.Errorf("Get(%q) = %q, want %q", name, got, want)
		}
	}
	if !query.Has("bare") || query.Has("missing") {
		t.Error("Has() must tell an empty value from a missing one")
	}
}

func TestValidateQuery(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) error { return Success(w, r, "ok") }
	server := NewServer(Group{Prefix: "/api/youtube", Use: []Middleware{ValidateQuery}, Routes: []Route{
		{"GET", "/audio", handler}, {"GET", "/video", handler}, {"GET", "/search", handler},
	}})
	for target, want := range map[string]string{
		"/api/youtube/search?q=a":              "",
		"/api/youtube/search?q=%20":            `Parameter "q" must be a non-empty string.`,
		"/api/youtube/search?q=a&q=b":          `Parameter "q" must be a non-empty string.`,
		"/api/youtube/search?q=a&quality=":     `Parameter "quality" must be a non-empty string.`,
		"/api/youtube/audio?url=x&quality=":    "", // Older bot clients send it.
		"/api/youtube/video?url=x&quality=":    "",
		"/api/youtube/video?url=x&quality=%20": `Parameter "quality" must be a non-empty string.`,
		"/api/youtube/video?url=":              `Parameter "url" must be a non-empty string.`,
	} {
		response := send(server, "GET", target, nil)
		if want == "" {
			if response.Code != 200 {
				t.Errorf("%s gave %d %s", target, response.Code, response.Body)
			}
		} else if response.Code != 400 || message(t, response) != want {
			t.Errorf("%s gave %d %s, want %s", target, response.Code, response.Body, want)
		}
	}
}

func TestQueryInteger(t *testing.T) {
	for value, want := range map[string]int{"": 7, "?limit=1": 1, "?limit=10": 10, "?limit=007": 7} {
		got, err := Query(httptest.NewRequest("GET", "/"+value, nil)).Integer("limit", 7, 10)
		if err != nil || got != want {
			t.Errorf("%q = %d, %v; want %d", value, got, err, want)
		}
	}
	for _, value := range []string{"0", "11", "-1", "1.5", "abc", "2cats", "99999999999999999999", ""} {
		_, err := Query(httptest.NewRequest("GET", "/?limit="+value, nil)).Integer("limit", 7, 10)
		if apperr.Status(err) != 400 || err.Error() != `Parameter "limit" must be an integer between 1 and 10.` {
			t.Errorf("limit=%q gave %v", value, err)
		}
	}
}

func TestJSONBody(t *testing.T) {
	server := only(func(w http.ResponseWriter, r *http.Request) error { return Success(w, r, string(Body(r))) }, JSONBody)
	for name, tt := range map[string]struct {
		kind, body string
		status     int
		answer     string
	}{
		"object":              {"application/json", `{"a":1}`, 200, `{"status":"success","data":"{\"a\":1}"}`},
		"charset":             {"application/json; charset=utf-8", ` [1] `, 200, `{"status":"success","data":" [1] "}`},
		"empty":               {"application/json", ``, 200, `{"status":"success","data":"{}"}`},
		"another type":        {"text/plain", `{"a":1}`, 200, `{"status":"success","data":""}`},
		"malformed":           {"application/json", `{"password":"private-value",}`, 400, `{"status":"fail","message":"Bad Request"}`},
		"two values":          {"application/json", `{} {}`, 400, `{"status":"fail","message":"Bad Request"}`},
		"not an object":       {"application/json", `"text"`, 400, `{"status":"fail","message":"Bad Request"}`},
		"more than 100 KB":    {"application/json", `{"a":"` + strings.Repeat("a", 102400) + `"}`, 413, `{"status":"fail","message":"Payload Too Large"}`},
		"exactly 100 KB":      {"application/json", `{"a":"` + strings.Repeat("a", 102400-8) + `"}`, 200, `{"status":"success","data":"{`},
		"compressed contents": {"application/json", `{}`, 415, `{"status":"fail","message":"Unsupported Media Type"}`},
	} {
		headers := map[string]string{"Content-Type": tt.kind}
		if name == "compressed contents" {
			headers["Content-Encoding"] = "gzip"
		}
		response := send(server, "POST", "/", headers, []byte(tt.body)...)
		if response.Code != tt.status || !strings.HasPrefix(response.Body.String(), tt.answer) {
			t.Errorf("%s: %d %.80s, want %d %s", name, response.Code, response.Body, tt.status, tt.answer)
		}
	}
}

func TestImageBody(t *testing.T) {
	server := only(func(w http.ResponseWriter, r *http.Request) error { return Success(w, r, len(Body(r))) }, ImageBody(100))
	for name, tt := range map[string]struct {
		kind   string
		size   int
		status int
		answer string
	}{
		"image":        {"image/png", 100, 200, `"data":100`},
		"another type": {"text/plain", 10, 200, `"data":0`},
		"too large":    {"image/webp", 101, 413, "Payload Too Large"},
	} {
		response := send(server, "POST", "/", map[string]string{"Content-Type": tt.kind}, make([]byte, tt.size)...)
		if response.Code != tt.status || !strings.Contains(response.Body.String(), tt.answer) {
			t.Errorf("%s: %d %s", name, response.Code, response.Body)
		}
	}
}

func TestPublicURL(t *testing.T) {
	client := netguard.New()
	client.Lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	server := only(ok, PublicURL(client, "example.com"))
	for query, status := range map[string]int{
		"": 200, "?url=https://www.example.com/x": 200, "?url=https://evil.test/": 403, "?url=https://u:p@example.com/": 400, "?url=x": 400,
	} {
		if response := send(server, "GET", "/"+query, nil); response.Code != status {
			t.Errorf("%q gave %d %s, want %d", query, response.Code, response.Body, status)
		}
	}
}

func TestLength(t *testing.T) {
	for text, want := range map[string]int{"": 0, "abc": 3, "é": 1, "😀": 2, "\xff": 1} {
		if got := Length(text); got != want {
			t.Errorf("Length(%q) = %d, want %d", text, got, want)
		}
	}
}

func TestLeavingIsNotAnError(t *testing.T) {
	var log strings.Builder
	usual := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(usual)
	server := NewServer(Group{Routes: []Route{{Method: "GET", Path: "/slow", Handler: func(w http.ResponseWriter, r *http.Request) error {
		return fmt.Errorf("asking a provider: %w", r.Context().Err())
	}}}})
	ctx, leave := context.WithCancel(t.Context())
	leave()
	server.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "GET", "/slow", nil))
	if log.Len() > 0 {
		t.Errorf("a client that left was logged: %s", log.String())
	}
}
