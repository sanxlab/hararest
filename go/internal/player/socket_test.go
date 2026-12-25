package player

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/sanxlab/hararest/go/internal/web"
)

// newServer serves the pages and the sockets on one port like the real server.
func newServer(t *testing.T, service *Service, origin web.OriginCheck) *httptest.Server {
	site, sockets := newSite(service, nil), service.WebSocket(origin)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "websocket" {
			sockets.ServeHTTP(w, r)
		} else {
			site.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(service.Close)
	return server
}

// listen receives a whole song.
func listen(t *testing.T, socket *websocket.Conn) (start string, audio []byte) {
	next := func() (websocket.MessageType, []byte, error) { return socket.Read(t.Context()) }
	socket.SetReadLimit(4 + 64<<10)
	kind, content, err := next()
	if err != nil || kind != websocket.MessageText {
		t.Errorf("first message = %v %.100s, %v", kind, content, err)
	}
	start = string(content)
	for index := 0; ; index++ {
		kind, content, err = next()
		if err != nil || kind != websocket.MessageBinary {
			break
		}
		if number := binary.BigEndian.Uint32(content); number != uint32(index) {
			t.Errorf("chunk %d has number %d", index, number)
		}
		if size := len(content) - 4; size > 64<<10 || len(audio)%(64<<10) != 0 {
			t.Errorf("chunk %d has %d bytes", index, size)
		}
		audio = append(audio, content[4:]...)
	}
	if err != nil || string(content) != `{"type":"end"}` {
		t.Errorf("last message = %v %.100s, %v", kind, content, err)
	}
	if _, _, err = next(); websocket.CloseStatus(err) != websocket.StatusNormalClosure || !strings.Contains(err.Error(), "Audio complete") {
		t.Errorf("the socket ended with %v", err)
	}
	return start, audio
}

func TestStreams(t *testing.T) {
	server := newServer(t, newService(newYouTube(t), address), web.OriginCheck{})
	var listening sync.WaitGroup
	for query, want := range map[string]struct {
		start string
		audio []byte
	}{
		songA: {`{"type":"start","totalChunks":3,"size":150001,"mimeType":"audio/mpeg"}`, audioA},
		songB: {`{"type":"start","totalChunks":2,"size":81000,"mimeType":"audio/mpeg"}`, audioB},
	} {
		song := play(t, server.Config.Handler, query)
		listening.Go(func() {
			socket, response, err := websocket.Dial(t.Context(), server.URL+"/ws/player/"+song.ID, &websocket.DialOptions{
				// Any page that knows the address may play the song.
				HTTPHeader:   http.Header{"Origin": {"https://chat.example"}},
				Subprotocols: []string{"audio", "other"}, CompressionMode: websocket.CompressionContextTakeover,
			})
			if err != nil {
				t.Error(err)
				return
			}
			defer socket.CloseNow()
			if socket.Subprotocol() != "audio" || response.Header.Get("Sec-WebSocket-Extensions") != "" {
				t.Errorf("handshake = %v", response.Header)
			}
			if start, audio := listen(t, socket); start != want.start || !bytes.Equal(audio, want.audio) {
				t.Errorf("start = %s, then %d bytes", start, len(audio))
			}
		})
		if response, err := http.Get(server.URL + "/player/" + song.ID); err != nil || response.StatusCode != 200 {
			t.Errorf("the page next to the sockets gave %v, %v", response, err)
		} else {
			_ = response.Body.Close()
		}
	}
	listening.Wait()
}

func TestRefusedSockets(t *testing.T) {
	const cloudflare, elsewhere = "198.51.100.7, 172.64.1.2", "172.64.1.2, 8.8.4.4"
	secret := strings.Repeat("a", 64)
	open := web.OriginCheck{}
	locked := web.OriginCheck{Enabled: true, Clients: 1}
	secured := web.OriginCheck{Enabled: true, Clients: 1, Secrets: []string{secret}}
	unknown := "/ws/player/" + strings.Repeat("a", 48)
	for _, test := range []struct {
		name    string
		origin  web.OriginCheck
		path    string // "" is a known song.
		headers map[string]string
		status  int
	}{
		{"unknown song", open, unknown, nil, 410},
		{"other path", open, "/ws/other", nil, 404},
		{"site", open, "/health", nil, 404},
		{"short number", open, unknown[:len(unknown)-1], nil, 404},
		{"capitals", open, "/ws/player/" + strings.Repeat("A", 48), nil, 404},
		{"query", open, unknown + "?a=1", nil, 404},
		{"without chain", locked, unknown, nil, 403},
		{"direct", locked, unknown, map[string]string{"X-Forwarded-For": "8.8.4.4"}, 403},
		{"forged chain", locked, unknown, map[string]string{"X-Forwarded-For": elsewhere}, 403},
		{"direct on another path", locked, "/ws/other", nil, 403},
		{"through Cloudflare", locked, unknown, map[string]string{"X-Forwarded-For": cloudflare}, 410},
		{"without secret", secured, unknown, map[string]string{"X-Forwarded-For": cloudflare}, 403},
		{"wrong secret", secured, unknown, map[string]string{"X-Forwarded-For": cloudflare, "X-Origin-Secret": strings.Repeat("b", 64)}, 403},
		{"direct with secret", secured, unknown, map[string]string{"X-Forwarded-For": "8.8.4.4", "X-Origin-Secret": secret}, 403},
		{"our zone", secured, unknown, map[string]string{"X-Forwarded-For": cloudflare, "X-Origin-Secret": secret}, 410},
		{"known song", open, "", nil, 101},
		{"old version", open, "", map[string]string{"Sec-WebSocket-Version": "7"}, 400},
		{"without version", open, "", map[string]string{"Sec-WebSocket-Version": ""}, 400},
		{"bad key", open, "", map[string]string{"Sec-WebSocket-Key": "short"}, 400},
	} {
		service := newService(newYouTube(t), address)
		server := newServer(t, service, test.origin)
		if test.path == "" {
			test.path = "/ws/player/" + play(t, server.Config.Handler, songA).ID
		}
		request, _ := http.NewRequest("GET", server.URL+test.path, nil)
		for name, value := range map[string]string{
			"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "AAAAAAAAAAAAAAAAAAAAAA==",
		} {
			request.Header.Set(name, value)
		}
		for name, value := range test.headers {
			request.Header.Set(name, value)
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != test.status {
			t.Errorf("%s gave %s, want %d", test.name, response.Status, test.status)
		}
		if test.status != 101 && !response.Close {
			t.Errorf("%s keeps the connection open", test.name)
		}
		if test.status == 403 || test.status == 404 || test.status == 410 {
			if body, err := io.ReadAll(response.Body); err != nil || len(body) > 0 || response.ContentLength != 0 {
				t.Errorf("%s: body %q, %v, headers %v", test.name, body, err, response.Header)
			}
		}
		_ = response.Body.Close()
	}
}

// pipes is a network without buffers: what is sent waits until it is read.
type pipes chan net.Conn

func (p pipes) Accept() (net.Conn, error) {
	if connection, open := <-p; open {
		return connection, nil
	}
	return nil, net.ErrClosed
}

func (p pipes) Close() error { close(p); return nil }

func (p pipes) Addr() net.Addr { return &net.TCPAddr{} }

// pipeServer serves on pipes. dial opens a socket and returns its status.
func pipeServer(t *testing.T, service *Service) (dial func(id string) (*websocket.Conn, int)) {
	network := make(pipes)
	server := &http.Server{Handler: service.WebSocket(web.OriginCheck{})}
	go func() { _ = server.Serve(network) }()
	client := &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		near, far := net.Pipe()
		network <- far
		return near, nil
	}}}
	t.Cleanup(func() {
		service.Close()
		client.CloseIdleConnections()
		_ = server.Close()
	})
	return func(id string) (*websocket.Conn, int) {
		socket, response, err := websocket.Dial(t.Context(), "http://api.example.com/ws/player/"+id, &websocket.DialOptions{HTTPClient: client})
		if response == nil {
			t.Fatal(err)
		}
		if err == nil {
			t.Cleanup(func() { _ = socket.CloseNow() })
		}
		return socket, response.StatusCode
	}
}

func TestSocketsAreFew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := newService(newYouTube(t), address)
		dial := pipeServer(t, service)
		site := newSite(service, nil)
		var ids []string
		for range 5 {
			ids = append(ids, play(t, site, songA).ID)
		}
		var sockets []*websocket.Conn
		for _, id := range ids[:4] {
			for range 4 {
				socket, status := dial(id)
				if status != 101 {
					t.Fatalf("socket %d gave %d", len(sockets)+1, status)
				}
				sockets = append(sockets, socket)
			}
			if _, status := dial(id); status != 429 {
				t.Errorf("a fifth listener of a song gave %d", status)
			}
		}
		if _, status := dial(ids[4]); status != 429 {
			t.Errorf("a seventeenth listener gave %d", status)
		}

		_ = sockets[0].CloseNow()
		synctest.Wait()
		if _, status := dial(ids[1]); status != 429 {
			t.Errorf("the free place belongs to another song, but got %d", status)
		}
		socket, status := dial(ids[0])
		if status != 101 {
			t.Fatalf("a free place gave %d", status)
		}
		service.remove(ids[0]) // A song that is playing goes on.
		if _, audio := listen(t, socket); !bytes.Equal(audio, audioA) {
			t.Errorf("got %d bytes", len(audio))
		}
		synctest.Wait()
		if _, status := dial(ids[4]); status != 101 {
			t.Errorf("the place of a finished listener gave %d", status)
		}
	})
}

func TestSlowListener(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := newService(newYouTube(t), address)
		dial := pipeServer(t, service)
		socket, _ := dial(play(t, newSite(service, nil), songA).ID)
		time.Sleep(2*time.Minute - time.Second)
		if _, content, err := socket.Read(t.Context()); err != nil {
			t.Errorf("the socket ended early: %s, %v", content, err)
		}
		time.Sleep(2 * time.Second)
		if _, _, err := socket.Read(t.Context()); err == nil || websocket.CloseStatus(err) != -1 {
			t.Errorf("after two minutes: %v", err)
		}
	})
}

func TestSocketsOnlyDeliver(t *testing.T) {
	for message, want := range map[string]struct {
		status websocket.StatusCode
		reason string
	}{
		"":                        {websocket.StatusPolicyViolation, "This connection only delivers audio."},
		strings.Repeat("x", 1024): {websocket.StatusPolicyViolation, "This connection only delivers audio."},
		strings.Repeat("x", 1025): {websocket.StatusMessageTooBig, ""},
	} {
		synctest.Test(t, func(t *testing.T) {
			service := newService(newYouTube(t), address)
			dial := pipeServer(t, service)
			socket, _ := dial(play(t, newSite(service, nil), songA).ID)
			socket.SetReadLimit(1 << 20)
			if err := socket.Write(t.Context(), websocket.MessageText, []byte(message)); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			var err error
			for err == nil {
				_, _, err = socket.Read(t.Context())
			}
			if websocket.CloseStatus(err) != want.status || !strings.Contains(err.Error(), want.reason) {
				t.Errorf("%d bytes ended the socket with %v", len(message), err)
			}
		})
	}
}

func TestSocketsAnswerPings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := newService(newYouTube(t), address)
		dial := pipeServer(t, service)
		socket, _ := dial(play(t, newSite(service, nil), songA).ID)
		pinged := make(chan error)
		go func() { pinged <- socket.Ping(t.Context()) }()
		synctest.Wait() // The ping is out, and the server waits for a reader of the song.
		if _, audio := listen(t, socket); !bytes.Equal(audio, audioA) {
			t.Errorf("got %d bytes", len(audio))
		}
		if err := <-pinged; err != nil {
			t.Error(err)
		}
	})
}

func TestShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := newService(newYouTube(t), address)
		dial := pipeServer(t, service)
		id := play(t, newSite(service, nil), songA).ID
		socket, _ := dial(id)
		service.Close()
		synctest.Wait()
		if _, _, err := socket.Read(t.Context()); err == nil || websocket.CloseStatus(err) != -1 {
			t.Errorf("the socket ended with %v", err)
		}
		if _, status := dial(id); status != 410 {
			t.Errorf("a new socket gave %d", status)
		}
	})
}

// Session IDs are bearer tokens.
func TestLogsAreAnonymous(t *testing.T) {
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(before)
	synctest.Test(t, func(t *testing.T) {
		service := newService(newYouTube(t), address)
		dial := pipeServer(t, service)
		id := play(t, newSite(service, nil), songA).ID
		finished, _ := dial(id)
		listen(t, finished)
		left, _ := dial(id)
		_, _, _ = left.Read(t.Context())
		_ = left.CloseNow()
		synctest.Wait()
		service.remove(id)
		dial(id)
		synctest.Wait()
		for _, want := range []string{
			`level=INFO msg="Player audio delivered" bytes=150001 ms=0`,
			`level=WARN msg="Player audio not delivered" sentChunks=0 totalChunks=3 ms=0`,
			`level=WARN msg="Player socket rejected" status=410`,
		} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("the log misses %s", want)
			}
		}
		if strings.Contains(log.String(), id) {
			t.Error("the log contains a session ID")
		}
	})
}
