package cai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/sanxlab/hararest/go/internal/jobs"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

var token = strings.Repeat("b", 40)

const chat = "0508820d-2346-4b7e-9a94-b26693e755a5"

// object is an event or a frame.
type object = map[string]any

// call is a command that arrived on the socket.
type call struct {
	number int
	object
}

func (c call) chatID() any {
	if turn := at(c.object, "payload", "turn", "turn_key", "chat_id"); turn != nil {
		return turn
	}
	return at(c.object, "payload", "chat", "chat_id")
}

// fakeAI is Character.AI on a network inside the test, so the clock of the
// test applies to it.
type fakeAI struct {
	service *Service
	queue   *jobs.Service
	site    http.Handler
	answers map[string]http.HandlerFunc // By path. The others are ordinary.
	greets  func(number int) any        // Answers the first two frames.
	accepts func(call) any              // Answers a command itself.
	replies func(call)                  // Runs after a command has been accepted.
	silent  bool                        // Without the pings of the real server.
	said    int

	lock     sync.Mutex
	requests []string // "GET neo.character.ai/user/"
	headers  []http.Header
	bodies   []string
	frames   []string
	sockets  []*websocket.Conn
}

// withAI runs test with a fake clock.
func withAI(t *testing.T, test func(t *testing.T, ai *fakeAI)) {
	synctest.Test(t, func(t *testing.T) {
		ai := &fakeAI{answers: map[string]http.HandlerFunc{}, queue: jobs.New(jobs.DefaultLimits, "")}
		network := make(pipes)
		server := &http.Server{Handler: ai}
		go func() { _ = server.Serve(network) }()
		transport := &http.Transport{DialTLSContext: network.dial}

		ai.service = newService(token, ai.queue, &netguard.Client{
			HTTP: &http.Client{Transport: transport},
			Lookup: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
			},
		})
		ai.site = newSite(ai.service)
		test(t, ai)
		ai.service.Close()
		ai.queue.Close()
		transport.CloseIdleConnections()
		_ = server.Close()
		for _, socket := range ai.sockets {
			_ = socket.CloseNow()
		}
	})
}

func newSite(service *Service) http.Handler {
	return web.NewServer(web.Group{Prefix: "/api/cai", Use: []web.Middleware{web.JSONBody}, Routes: service.Routes()})
}

// pipes is a network without buffers: what is sent waits until it is read.
type pipes chan net.Conn

func (p pipes) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	near, far := net.Pipe()
	select {
	case p <- far:
		return near, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p pipes) Accept() (net.Conn, error) {
	if connection, open := <-p; open {
		return connection, nil
	}
	return nil, net.ErrClosed
}

func (p pipes) Close() error { close(p); return nil }

func (p pipes) Addr() net.Addr { return &net.TCPAddr{} }

func (ai *fakeAI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	ai.lock.Lock()
	ai.requests = append(ai.requests, r.Method+" "+r.Host+r.RequestURI)
	ai.headers = append(ai.headers, r.Header)
	ai.bodies = append(ai.bodies, string(body))
	answer := ai.answers[r.URL.Path]
	ai.lock.Unlock()
	switch {
	case answer != nil:
		answer(w, r)
	case r.URL.Path == "/user/":
		_, _ = io.WriteString(w, `{"user":{"user":{"id":42,"name":"","username":"hara"}}}`)
	case r.URL.Path == "/character/v1/get_character_info":
		_, _ = io.WriteString(w, `{"character":{"external_id":"character_1","name":" Sample Character "}}`)
	case r.URL.Path == "/connection/websocket":
		ai.talk(w, r)
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

func (ai *fakeAI) talk(w http.ResponseWriter, r *http.Request) {
	socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	ai.lock.Lock()
	ai.sockets = append(ai.sockets, socket)
	ai.lock.Unlock()
	// Like the real server, it reads while it is still talking.
	commands, pings := make(chan call, 100), time.NewTicker(25*time.Second)
	defer close(commands)
	go func() {
		defer pings.Stop()
		for {
			select {
			case command, open := <-commands:
				if !open {
					return
				}
				ai.replies(command)
			case <-pings.C:
				if !ai.silent {
					ai.write(socket, object{})
				}
			}
		}
	}()
	for {
		_, message, err := socket.Read(context.Background())
		if err != nil {
			return
		}
		ai.lock.Lock()
		ai.frames = append(ai.frames, string(message))
		ai.lock.Unlock()
		var frame struct {
			ID                 int
			Connect, Subscribe object
			RPC                *struct{ Data object }
		}
		_ = json.Unmarshal(message, &frame)
		var answer any = object{"id": frame.ID}
		switch {
		case frame.ID == 0:
			continue // A pong.
		case frame.RPC != nil && ai.accepts != nil:
			answer = ai.accepts(call{frame.ID, frame.RPC.Data})
		case frame.RPC == nil && ai.greets != nil:
			answer = ai.greets(frame.ID)
		}
		if answer != nil {
			ai.write(socket, answer)
		}
		if frame.RPC != nil && ai.replies != nil {
			commands <- call{frame.ID, frame.RPC.Data}
		}
	}
}

func (ai *fakeAI) write(socket *websocket.Conn, frames ...any) {
	var lines []string
	for _, frame := range frames {
		line, _ := json.Marshal(frame)
		lines = append(lines, string(line))
	}
	_ = socket.Write(context.Background(), websocket.MessageText, []byte(strings.Join(lines, "\n")))
}

func pushed(event any) any {
	return object{"push": object{"channel": "user#42", "pub": object{"data": event}}}
}

// push sends events on the newest socket.
func (ai *fakeAI) push(events ...any) {
	for _, event := range events {
		ai.write(ai.newest(), pushed(event))
	}
}

func (ai *fakeAI) newest() *websocket.Conn {
	ai.lock.Lock()
	defer ai.lock.Unlock()
	return ai.sockets[len(ai.sockets)-1]
}

// with is a copy of an event with one more field.
func with(event any, name string, value any) object {
	changed := maps.Clone(event.(object))
	changed[name] = value
	return changed
}

// says is an event with what a character has said so far.
func says(chatID any, text string, final bool) object {
	return object{"command": "update_turn", "turn": object{
		"turn_key": object{"chat_id": chatID, "turn_id": "t"}, "author": object{"author_id": "char"}, "primary_candidate_id": "c",
		"candidates": []any{object{"candidate_id": "c", "raw_content": text, "is_final": final}},
	}}
}

func (ai *fakeAI) ask(method, target, body, key string) *httptest.ResponseRecorder {
	defer synctest.Wait()
	return send(ai.site, method, target, body, key)
}

func send(site http.Handler, method, target, body, key string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	recorder := httptest.NewRecorder()
	site.ServeHTTP(recorder, request)
	return recorder
}

// job starts a job and returns its number.
func (ai *fakeAI) job(t *testing.T, target, body, key string) string {
	t.Helper()
	response := ai.ask("POST", target, body, key)
	var answer struct{ Data jobs.Snapshot }
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != 202 {
		t.Fatalf("%s %s gave %d %s", target, body, response.Code, response.Body)
	}
	return answer.Data.ID
}

// say sends a message in a job.
func (ai *fakeAI) say(t *testing.T, chatID, text string) string {
	t.Helper()
	ai.said++
	return ai.job(t, "/api/cai/chats/"+chatID+"/messages", `{"characterId":"character_1","text":"`+text+`"}`, fmt.Sprintf("message-key-%06d", ai.said))
}

// outcome waits for a job and returns its result and how long it took.
func (ai *fakeAI) outcome(t *testing.T, id string) (result string, took time.Duration) {
	t.Helper()
	for started := time.Now(); ; time.Sleep(100 * time.Millisecond) {
		synctest.Wait()
		job, err := ai.queue.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if job.State == jobs.Failed {
			t.Fatalf("the job failed: %s", job.Error)
		}
		if job.State == jobs.Ready {
			written, _ := web.Encode(job.Result)
			return string(written), time.Since(started).Truncate(time.Second)
		}
	}
}

func done(value string) string { return `{"kind":"data","data":{"ok":true,"value":` + value + `}}` }

func failed(code string) string {
	return `{"kind":"data","data":{"ok":false,"code":"` + code + `","message":"` + explanations[code] + `"}}`
}

var explanations = map[string]string{
	"chat_not_found": "Obrolan tidak ditemukan di c.ai.",
	"rate_limited":   "Karakter sedang sibuk melayani banyak orang. Coba lagi sebentar lagi.",
	"timeout":        "Karakter tidak membalas tepat waktu. Coba kirim lagi.",
	"filtered":       "Pesan ini ditolak filter c.ai. Coba kalimat lain.",
	"account":        "Akun c.ai bot sedang bermasalah. Hubungi owner.",
	"unavailable":    "c.ai sedang tidak tersedia. Coba lagi nanti.",
}
