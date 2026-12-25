package cai

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/jobs"
)

const key = "cai-test-key-0123456789"

func TestUnconfigured(t *testing.T) {
	queue := jobs.New(jobs.DefaultLimits, "")
	defer queue.Close()
	service := New("", queue)
	defer service.Close()
	site := newSite(service)
	for _, request := range [][3]string{
		{"GET", "/api/cai/characters?q=sample", ""},
		{"GET", "/api/cai/characters?limit=wrong", ""},
		{"POST", "/api/cai/chats", `{"characterId":"character_1"}`},
		{"POST", "/api/cai/chats/" + chat + "/messages", `{"characterId":"character_1","text":"halo"}`},
	} {
		response := send(site, request[0], request[1], request[2], key)
		if response.Code != 503 || response.Body.String() != `{"status":"error","message":"Fitur c.ai belum dikonfigurasi."}` {
			t.Errorf("%s gave %d %s", request[1], response.Code, response.Body)
		}
	}
}

func body(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, text) }
}

func status(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, `{"error":"secret upstream detail"}`)
	}
}

func TestSearch(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.answers["/search/v1/character"] = body(`{"characters":[
			{"external_id":"id-1","participant__name":" Sample One ","name":"other","user__username":"xyz","participant__num_interactions":"12000000","title":"A sample"},
			{"external_id":"id-2","participant__name":"","name":"Sample Two","author_info":{"username":"abc"},"num_interactions":3},
			{"external_id":"id-3","name":5}, "text", null, {"name":"Without ID"},
			{"external_id":"id-4","name":"Sample Four","user__username":{},"author_info":"x","num_interactions":"many","title":7},
			{"external_id":"id-5","name":"Sample Five","participant__num_interactions":null,"num_interactions":" 1.5e3 "}
		]}`)
		response := ai.ask("GET", "/api/cai/characters?q=%20sample+%26%20one%20", "", "")
		want := `{"status":"success","data":{"characters":[` +
			`{"id":"id-1","name":"Sample One","title":"A sample","author":"xyz","interactions":12000000},` +
			`{"id":"id-2","name":"Sample Two","title":"","author":"abc","interactions":3},` +
			`{"id":"id-4","name":"Sample Four","title":"","author":"","interactions":0},` +
			`{"id":"id-5","name":"Sample Five","title":"","author":"","interactions":1500}]}}`
		if response.Code != 200 || response.Body.String() != want || response.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("answer = %d %v\n%s\nwant\n%s", response.Code, response.Header(), response.Body, want)
		}
		if response := ai.ask("GET", "/api/cai/characters?q=sample&limit=1", "", ""); !strings.HasSuffix(response.Body.String(), `"interactions":12000000}]}}`) {
			t.Errorf("one character = %s", response.Body)
		}
		if want := "GET neo.character.ai/search/v1/character?query=sample+%26+one"; ai.requests[0] != want {
			t.Errorf("asked %s, want %s", ai.requests[0], want)
		}
		for name, want := range map[string]string{
			"Accept": "application/json", "Accept-Language": "*", "Content-Type": "application/json", "Authorization": "Token " + token,
			"Origin": "https://character.ai", "Referer": "https://character.ai/",
			"User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36",
		} {
			if got := ai.headers[0].Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		if strings.Contains(ai.requests[0]+ai.bodies[0], token) {
			t.Error("the token is not only in the Authorization header")
		}
	})
}

func TestPopularCharacters(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.answers["/api/feed/recommended"] = body(`{"contents":[
			{"character_item":{"external_id":"f-1","participant__name":"Sample One","user__username":"w","participant__num_interactions":5,"title":"Hi"}},
			{"banner":{}}, null, {"character_item":{"external_id":"f-2","name":"Sample Two"}}, {"character_item":{"external_id":"f-3","name":"Extra"}}
		]}`)
		for _, target := range []string{"/api/cai/characters?limit=2", "/api/cai/characters?limit=2&q=+", "/api/cai/characters?limit=2&q=a&q=b"} {
			response := ai.ask("GET", target, "", "")
			if want := `{"status":"success","data":{"characters":[{"id":"f-1","name":"Sample One","title":"Hi","author":"w","interactions":5},` +
				`{"id":"f-2","name":"Sample Two","title":"","author":"","interactions":0}]}}`; response.Body.String() != want {
				t.Errorf("%s gave %d %s", target, response.Code, response.Body)
			}
		}
		if ai.requests[0] != "POST feed.api.character.ai/api/feed/recommended" ||
			ai.bodies[0] != `{"page_size":10,"options":{"component_types":[3,7,8,9,10,11]}}` {
			t.Errorf("asked %s %s", ai.requests[0], ai.bodies[0])
		}
		ai.answers["/api/feed/recommended"] = status(500)
		if response := ai.ask("GET", "/api/cai/characters", "", ""); response.Code != 503 {
			t.Errorf("a broken feed gave %d %s", response.Code, response.Body)
		}
		for _, odd := range []string{`{}`, `[]`, `null`, `{"contents":"x"}`} {
			ai.answers["/api/feed/recommended"] = body(odd)
			if response := ai.ask("GET", "/api/cai/characters", "", ""); response.Body.String() != `{"status":"success","data":{"characters":[]}}` {
				t.Errorf("%s gave %d %s", odd, response.Code, response.Body)
			}
		}
	})
}

func TestInvalidSearches(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.answers["/api/feed/recommended"] = body(`{}`)
		ai.answers["/search/v1/character"] = body(`{}`)
		const limit, long = "limit harus 1 sampai 10.", "q maksimal 100 karakter."
		for query, want := range map[string]string{
			"limit=11": limit, "limit=0": limit, "limit=-1": limit, "limit=1.5": limit, "limit=x": limit, "limit=": limit, "limit=2&limit=3": limit,
			"q=" + strings.Repeat("x", 101): long, "q=" + strings.Repeat("%F0%9F%8E%B5", 51): long, "limit=0&q=" + strings.Repeat("x", 101): long,
			"limit=10": "", "limit=+5+": "", "limit=5.0": "", "limit=1e1": "", "q=+" + strings.Repeat("x", 100) + "+": "",
		} {
			response := ai.ask("GET", "/api/cai/characters?"+query, "", "")
			if want == "" && response.Code != 200 || want != "" && (response.Code != 400 || !strings.Contains(response.Body.String(), want)) {
				t.Errorf("%.40s gave %d %s", query, response.Code, response.Body)
			}
		}
	})
}

func hang(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

func drop(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

func TestSearchFailures(t *testing.T) {
	cut := func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"characters":[`)
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
	for name, test := range map[string]struct {
		answer   http.HandlerFunc
		status   int
		code     string
		requests int
		took     time.Duration
	}{
		"unauthorized": {status(401), 503, "account", 1, 0},
		"forbidden":    {status(403), 503, "account", 1, 0},
		"busy":         {status(429), 429, "rate_limited", 1, 0},
		"broken":       {status(500), 503, "unavailable", 1, 0},
		"missing":      {status(404), 503, "unavailable", 1, 0},
		"not JSON":     {body("<html>secret upstream detail</html>"), 503, "unavailable", 1, 0},
		"more":         {body(`{"characters":[]} secret upstream detail`), 503, "unavailable", 1, 0},
		"dropped":      {drop, 503, "unavailable", 2, 0},
		"cut":          {cut, 503, "unavailable", 1, 0},
		"slow":         {hang, 503, "timeout", 1, 15 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			withAI(t, func(t *testing.T, ai *fakeAI) {
				ai.answers["/search/v1/character"] = test.answer
				started := time.Now()
				response := ai.ask("GET", "/api/cai/characters?q=sample", "", "")
				word := "error"
				if test.status < 500 {
					word = "fail"
				}
				if want := `{"status":"` + word + `","message":"` + explanations[test.code] + `"}`; response.Code != test.status || response.Body.String() != want {
					t.Errorf("answer = %d %s, want %s", response.Code, response.Body, want)
				}
				if took := time.Since(started); len(ai.requests) != test.requests || took != test.took {
					t.Errorf("asked %q for %s", ai.requests, took)
				}
			})
		})
	}
}

func TestOneNetworkErrorIsForgiven(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.answers["/search/v1/character"] = func(w http.ResponseWriter, _ *http.Request) {
			if len(ai.requests) == 1 {
				panic(http.ErrAbortHandler)
			}
			_, _ = io.WriteString(w, `{"characters":[{"external_id":"id-1","name":"Sample"}]}`)
		}
		if response := ai.ask("GET", "/api/cai/characters?q=sample", "", ""); response.Code != 200 || len(ai.requests) != 2 {
			t.Errorf("answer = %d %s after %q", response.Code, response.Body, ai.requests)
		}
	})
}

func TestJobAnswers(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.replies = func(call call) { ai.push(says(call.chatID(), "Halo", true)) }
		const target = "/api/cai/chats/" + chat + "/messages"
		first := ai.ask("POST", target, `{"characterId":"character_1","text":" halo "}`, key)
		again := ai.ask("POST", target, `{"text":"halo","characterId":"character_1"}`, key)
		if first.Code != 202 || first.Header().Get("Retry-After") != "5" || first.Header().Get("Cache-Control") != "no-store" ||
			!strings.HasPrefix(first.Header().Get("Location"), "/api/jobs/") || again.Header().Get("Location") != first.Header().Get("Location") {
			t.Errorf("answers = %d %v %s and %d %v", first.Code, first.Header(), first.Body, again.Code, again.Header())
		}
		for body, want := range map[string]int{
			`{"characterId":"character_1","text":"lain"}`: 409, `{"characterId":"character_2","text":"halo"}`: 409,
		} {
			if response := ai.ask("POST", target, body, key); response.Code != want {
				t.Errorf("%s with the same key gave %d", body, response.Code)
			}
		}
		if response := ai.ask("POST", "/api/cai/chats", `{"characterId":"character_1"}`, key); response.Code != 409 {
			t.Errorf("a chat with the key of a message gave %d", response.Code)
		}
		if result, _ := ai.outcome(t, strings.TrimPrefix(first.Header().Get("Location"), "/api/jobs/")); result != done(`{"reply":"Halo"}`) {
			t.Errorf("result = %s", result)
		}
	})
}

func TestInvalidJobs(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		const chats, messages, valid = "/api/cai/chats", "/api/cai/chats/" + chat + "/messages", `{"characterId":"character_1","text":"halo"}`
		long := func(size int) string {
			return `{"characterId":"character_1","text":"` + strings.Repeat("x", size) + `"}`
		}
		for _, test := range []struct {
			target, body, key string
			message           string // "" when it is accepted.
		}{
			{chats, ``, "", "characterId tidak valid."},
			{chats, `[]`, "", "characterId tidak valid."},
			{chats, `{"characterId":5}`, "", "characterId tidak valid."},
			{chats, `{"characterId":"short"}`, "", "characterId tidak valid."},
			{chats, `{"characterId":"bad id!!!"}`, "", "characterId tidak valid."},
			{chats, `{"characterId":"` + strings.Repeat("x", 65) + `"}`, "", "characterId tidak valid."},
			{chats, `{"CharacterId":"character_1"}`, "", "characterId tidak valid."},
			{chats, `{"characterId":"character_1"}`, "short", "Idempotency-Key harus terdiri dari 16–128 huruf, angka, _ atau -."},
			{chats, `{"characterId":"character_1"}`, "", ""},
			{messages, valid, "", "Idempotency-Key wajib diisi."},
			{messages, valid, "short", "Idempotency-Key harus terdiri dari 16–128 huruf, angka, _ atau -."},
			{"/api/cai/chats/not-a-uuid/messages", valid, key, "chatId tidak valid."},
			{messages, `{"characterId":"bad id!","text":"halo"}`, key, "characterId tidak valid."},
			{messages, `{"characterId":"character_1"}`, key, "text harus 1 sampai 2000 karakter."},
			{messages, `{"characterId":"character_1","text":5}`, key, "text harus 1 sampai 2000 karakter."},
			{messages, `{"characterId":"character_1","text":"   "}`, key, "text harus 1 sampai 2000 karakter."},
			{messages, long(2001), key, "text harus 1 sampai 2000 karakter."},
			{strings.ToUpper(messages), long(2000), key, ""},
		} {
			response := ai.ask("POST", test.target, test.body, test.key)
			if test.message == "" && response.Code != 202 || test.message != "" && (response.Code != 400 || !strings.Contains(response.Body.String(), test.message)) {
				t.Errorf("%s %.60s gave %d %s", test.target, test.body, response.Code, response.Body)
			}
		}
	})
}

func TestStartedChats(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.replies = func(call call) {
			ai.push(object{"command": "create_chat_response", "chat": object{"chat_id": call.chatID()}},
				says(call.chatID(), "Ha", false), says(call.chatID(), " Halo ", true))
		}
		result, _ := ai.outcome(t, ai.job(t, "/api/cai/chats", `{"characterId":"character_1"}`, ""))
		if len(ai.frames) != 3 {
			t.Fatalf("frames = %q", ai.frames)
		}
		if ai.frames[0] != `{"connect":{},"id":1}` || ai.frames[1] != `{"id":2,"subscribe":{"channel":"user#42"}}` {
			t.Errorf("greeting = %q", ai.frames[:2])
		}
		sent := parse(t, ai.frames[2])
		chatID, _ := at(sent, "rpc", "data", "payload", "chat", "chat_id").(string)
		requestID, _ := at(sent, "rpc", "data", "request_id").(string)
		if !chatIDFormat.MatchString(chatID) || !chatIDFormat.MatchString(requestID) || chatID[14] != '4' || chatID == requestID {
			t.Errorf("chat %q, request %q", chatID, requestID)
		}
		want := `{"id":3,"rpc":{"data":{"command":"create_chat","payload":{"chat":{"character_id":"character_1","chat_id":"` + chatID +
			`","creator_id":"42","type":"TYPE_ONE_ON_ONE","visibility":"VISIBILITY_PRIVATE"},"chat_type":"TYPE_ONE_ON_ONE","with_greeting":true},` +
			`"request_id":"` + requestID + `"},"method":"unused_command"}}`
		if ai.frames[2] != want {
			t.Errorf("command = %s, want %s", ai.frames[2], want)
		}
		if want := done(`{"chatId":"` + chatID + `","characterName":"Sample Character","greeting":"Halo"}`); result != want {
			t.Errorf("result = %s, want %s", result, want)
		}

		if want := []string{
			"POST neo.character.ai/character/v1/get_character_info", "GET neo.character.ai/user/", "GET neo.character.ai/connection/websocket",
		}; !slices.Equal(ai.requests, want) || ai.bodies[0] != `{"external_id":"character_1"}` {
			t.Errorf("asked %q %s", ai.requests, ai.bodies[0])
		}
		for name, want := range map[string]string{
			"Origin": "https://character.ai", "Accept-Language": "en-US,en;q=0.9", "Cookie": `HTTP_AUTHORIZATION="Token ` + token + `"`,
			"User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36",
		} {
			if got := ai.headers[2].Get(name); got != want {
				t.Errorf("the socket has %s = %q, want %q", name, got, want)
			}
		}
		if strings.Contains(strings.Join(ai.frames, ""), token) {
			t.Error("the token is in a frame")
		}
	})
}

func TestOutcomesOfNewChats(t *testing.T) {
	const info, user, socket, chatID = "/character/v1/get_character_info", "/user/", "/connection/websocket", "chat-of-the-server"
	created := object{"command": "create_chat_response", "chat": object{"chat_id": chatID}}
	greeted := func(name, greeting string) string {
		return done(`{"chatId":"` + chatID + `","characterName":"` + name + `","greeting":"` + greeting + `"}`)
	}
	for name, test := range map[string]struct {
		path   string // That gets another answer.
		answer http.HandlerFunc
		events []any
		want   string
		took   time.Duration
	}{
		"other number":       {"", nil, []any{created, says(chatID, " Halo ", true)}, greeted("Sample Character", "Halo"), 0},
		"no greeting":        {"", nil, []any{created}, greeted("Sample Character", ""), 90 * time.Second},
		"empty greeting":     {"", nil, []any{created, says(chatID, " ", true)}, greeted("Sample Character", ""), 0},
		"part of a greeting": {"", nil, []any{created, says(chatID, " Hal", false)}, greeted("Sample Character", "Hal"), 90 * time.Second},
		"silence":            {"", nil, nil, failed("timeout"), 90 * time.Second},
		"names in a list":    {info, body(`{"character":[{"name":"Sample"}]}`), []any{created, says(chatID, "Halo", true)}, greeted("Sample", "Halo"), 0},
		"without a name":     {info, body(`{"character":{}}`), nil, failed("unavailable"), 0},
		"unknown character":  {info, status(404), nil, failed("unavailable"), 0},
		"busy":               {info, status(429), nil, failed("rate_limited"), 0},
		"slow":               {info, hang, nil, failed("timeout"), 15 * time.Second},
		"no account":         {user, body(`{"user":{"user":{"id":""},"id":7}}`), nil, failed("account"), 0},
		"old token":          {user, status(401), nil, failed("account"), 0},
		"account is down":    {user, status(500), nil, failed("unavailable"), 0},
		"token for socket":   {socket, status(401), nil, failed("account"), 0},
		"blocked socket":     {socket, status(403), nil, failed("account"), 0},
		"no socket":          {socket, status(502), nil, failed("unavailable"), 0},
		"dropped socket":     {socket, drop, nil, failed("unavailable"), 0},
		"slow socket":        {socket, hang, nil, failed("unavailable"), 15 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			withAI(t, func(t *testing.T, ai *fakeAI) {
				ai.answers[test.path] = test.answer
				ai.replies = func(call call) {
					for i, event := range test.events {
						if i == 0 {
							event = with(event, "request_id", call.object["request_id"])
						}
						ai.push(event)
					}
				}
				result, took := ai.outcome(t, ai.job(t, "/api/cai/chats", `{"characterId":"character_1"}`, ""))
				if result != test.want || took != test.took {
					t.Errorf("%s after %s, want %s after %s", result, took, test.want, test.took)
				}
			})
		})
	}
}

func TestRefusedConnections(t *testing.T) {
	for name, test := range map[string]struct {
		welcome, subscription any // nil when the server says nothing.
		want                  string
		took                  time.Duration
	}{
		"no welcome":      {nil, nil, failed("timeout"), 15 * time.Second},
		"no subscription": {object{"id": 1}, nil, failed("timeout"), 15 * time.Second},
		"refused":         {object{"id": 1, "error": object{"code": 101, "message": "unauthorized"}}, nil, failed("unavailable"), 0},
		"wrong channel":   {object{"id": 1}, object{"id": 2, "error": object{"code": 103}}, failed("unavailable"), 0},
	} {
		t.Run(name, func(t *testing.T) {
			withAI(t, func(t *testing.T, ai *fakeAI) {
				ai.greets = func(number int) any { return []any{test.welcome, test.subscription}[number-1] }
				if result, took := ai.outcome(t, ai.say(t, chat, "halo")); result != test.want || took != test.took {
					t.Errorf("%s after %s, want %s after %s", result, took, test.want, test.took)
				}
			})
		})
	}
}
