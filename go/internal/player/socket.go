package player

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/sanxlab/hararest/go/internal/web"
)

const (
	maxSockets    = 16
	maxListeners  = 4 // Of one song.
	maxSocketTime = 2 * time.Minute
	chunkBytes    = 64 << 10
)

var socketPath = regexp.MustCompile(`^/ws/player/([a-f0-9]{48})$`)

// WebSocket answers every upgrade request to this server.
func (s *Service) WebSocket(origin web.OriginCheck) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close") // Only a successful upgrade changes this.
		song, refusal := s.admit(r, origin)
		if song == nil {
			// Session IDs are bearer tokens and are never logged.
			slog.Warn("Player socket rejected", "status", refusal)
			w.WriteHeader(refusal)
			return
		}
		defer s.leave(song)
		protocol, _, _ := strings.Cut(r.Header.Get("Sec-WebSocket-Protocol"), ",")
		socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			Subprotocols:       []string{strings.TrimSpace(protocol)}, // A browser that names some wants one back.
			InsecureSkipVerify: true,                                  // The card works in any page.
		})
		if err != nil {
			return // Accept has answered.
		}
		s.deliver(socket, song)
	})
}

// admit finds the song a socket is for and takes a place for the listener, or
// says with which status to refuse it.
func (s *Service) admit(r *http.Request, origin web.OriginCheck) (song *session, refusal int) {
	if !origin.Allows(r) {
		return nil, http.StatusForbidden
	}
	path := socketPath.FindStringSubmatch(r.RequestURI)
	if path == nil {
		return nil, http.StatusNotFound
	}
	s.lock.Lock()
	defer s.lock.Unlock()
	if song = s.sessions[path[1]]; song == nil {
		return nil, http.StatusGone
	}
	if s.sockets >= maxSockets || song.listeners >= maxListeners {
		return nil, http.StatusTooManyRequests
	}
	s.sockets++
	song.listeners++
	return song, 0
}

func (s *Service) leave(song *session) {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.sockets--
	song.listeners--
}

func (s *Service) deliver(socket *websocket.Conn, song *session) {
	ctx, cancel := context.WithTimeout(s.running, maxSocketTime)
	defer cancel()
	socket.SetReadLimit(1024)
	go func() {
		defer cancel()
		// Reading also answers pings and notices a listener who leaves.
		if _, _, err := socket.Read(ctx); err == nil {
			_ = socket.Close(websocket.StatusPolicyViolation, "This connection only delivers audio.")
		}
	}()

	started := time.Now()
	sent, err := stream(ctx, socket, song.audio)
	if err != nil { // The listener went away, or was too slow.
		slog.Warn("Player audio not delivered", "sentChunks", sent, "totalChunks", chunks(song.audio), "ms", time.Since(started).Milliseconds())
		_ = socket.CloseNow()
		return
	}
	slog.Info("Player audio delivered", "bytes", len(song.audio), "ms", time.Since(started).Milliseconds())
	_ = socket.Close(websocket.StatusNormalClosure, "Audio complete")
}

func chunks(audio []byte) int { return (len(audio) + chunkBytes - 1) / chunkBytes }

// stream sends audio in numbered chunks. Every write waits for the one before,
// so a slow listener cannot queue a whole song.
func stream(ctx context.Context, socket *websocket.Conn, audio []byte) (sent int, err error) {
	start := fmt.Appendf(nil, `{"type":"start","totalChunks":%d,"size":%d,"mimeType":"audio/mpeg"}`, chunks(audio), len(audio))
	if err := socket.Write(ctx, websocket.MessageText, start); err != nil {
		return 0, err
	}
	frame := make([]byte, 4, 4+chunkBytes)
	for chunk := range slices.Chunk(audio, chunkBytes) {
		binary.BigEndian.PutUint32(frame, uint32(sent))
		if err := socket.Write(ctx, websocket.MessageBinary, append(frame, chunk...)); err != nil {
			return sent, err
		}
		sent++
	}
	return sent, socket.Write(ctx, websocket.MessageText, []byte(`{"type":"end"}`))
}
