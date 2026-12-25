// Package player prepares songs for the web player and streams them.
package player

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
	"github.com/sanxlab/hararest/go/internal/youtube"
)

// YouTube finds and downloads songs.
type YouTube interface {
	Search(ctx context.Context, query string, limit int) ([]youtube.SearchResult, error)
	Info(ctx context.Context, url string) (*youtube.VideoInfo, error)
	DownloadAudio(ctx context.Context, url string, options youtube.Download) (string, error)
}

// Songs are kept in memory, so they are few and short.
const (
	maxSessions = 8
	maxPending  = 2
	maxBytes    = 24 << 20
	maxSeconds  = 600
	lifetime    = 30 * time.Minute
)

// Service holds the songs that listeners may play.
type Service struct {
	songs     YouTube
	guard     *netguard.Client
	publicURL string
	running   context.Context // Ends with Close.
	stop      context.CancelFunc

	lock     sync.Mutex
	sessions map[string]*session
	pending  int // Songs that are being prepared.
	sockets  int
}

// session is a song that is ready to play.
type session struct {
	card
	server    string // Where listeners reach this server.
	audio     []byte
	listeners int
}

// track is what a listener has to know about a song.
type track struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	Artist    string  `json:"artist"`
	Duration  float64 `json:"duration"`
	Size      int     `json:"size"`
	MimeType  string  `json:"mimeType"`
	ExpiresAt string  `json:"expiresAt"`
	SocketURL string  `json:"wsUrl"`
	PlayerURL string  `json:"playerUrl"`
}

// New makes a service. publicURL is where listeners reach this server; when it
// is empty every request has to say it.
func New(songs YouTube, publicURL string) *Service {
	running, stop := context.WithCancel(context.Background())
	return &Service{
		songs: songs, guard: netguard.New(), publicURL: publicURL, running: running, stop: stop,
		sessions: map[string]*session{},
	}
}

// Close forgets all songs, cuts the sockets and refuses new ones.
func (s *Service) Close() {
	s.stop()
	s.lock.Lock()
	defer s.lock.Unlock()
	clear(s.sessions)
}

func (s *Service) find(id string) *session {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.sessions[id]
}

func (s *Service) remove(id string) {
	s.lock.Lock()
	defer s.lock.Unlock()
	delete(s.sessions, id)
}

// prepare downloads a song and keeps it for a while.
func (s *Service) prepare(ctx context.Context, query, baseURL string) (*session, error) {
	if strings.TrimSpace(query) == "" || web.Length(query) > 500 {
		return nil, apperr.New(400, "Query must be a non-empty string of at most 500 characters.")
	}
	if s.publicURL != "" {
		baseURL = s.publicURL
	}
	server, err := origin(baseURL)
	if err != nil {
		return nil, err
	}
	if err := s.reserve(); err != nil {
		return nil, err
	}
	defer s.release()
	info, audio, err := s.fetch(ctx, strings.TrimSpace(query))
	if ctx.Err() != nil {
		return nil, apperr.New(408, "Penyiapan audio dibatalkan atau melewati batas waktu.")
	} else if err != nil {
		return nil, err
	}
	song := newSession(info, audio, server)
	return song, s.keep(song)
}

// origin reads the address of a server, such as "https://api.example.com".
// It never comes from the Host header: whoever sends the request chooses that.
func origin(raw string) (string, error) {
	address, err := netguard.ParseURL(raw)
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Host == "" || address.User != nil ||
		address.RawQuery != "" || address.Fragment != "" || (address.Path != "" && address.Path != "/") {
		return "", apperr.New(400, "Base URL player harus berupa origin HTTP(S) API yang valid. Atur PLAYER_PUBLIC_URL atau kirim baseUrl.")
	}
	usualPort := map[string]string{"http": ":80", "https": ":443"}[address.Scheme]
	return address.Scheme + "://" + strings.TrimSuffix(strings.ToLower(address.Host), usualPort), nil
}

// reserve takes a place before the slow work starts.
func (s *Service) reserve() error {
	s.lock.Lock()
	defer s.lock.Unlock()
	if s.running.Err() != nil || s.pending >= maxPending || len(s.sessions)+s.pending >= maxSessions {
		return apperr.New(503, "Player sedang penuh. Coba lagi setelah beberapa saat.")
	}
	s.pending++
	return nil
}

func (s *Service) release() {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.pending--
}

func (s *Service) keep(song *session) error {
	s.lock.Lock()
	defer s.lock.Unlock()
	if s.running.Err() != nil {
		return apperr.New(503, "Player sedang dimatikan.")
	}
	s.sessions[song.ID] = song
	id := song.ID // The timer must not hold on to the audio.
	time.AfterFunc(lifetime, func() { s.remove(id) })
	return nil
}

func newSession(info *youtube.VideoInfo, audio []byte, server string) *session {
	var random [24]byte
	_, _ = rand.Read(random[:]) // Never fails; it would crash the program.
	id := hex.EncodeToString(random[:])
	return &session{server: server, audio: audio, card: newCard(track{
		ID: id, Title: info.Title, Artist: info.Channel.Name.Value, Duration: info.Duration.Value, Size: len(audio), MimeType: "audio/mpeg",
		ExpiresAt: web.ISOTime(time.Now().Add(lifetime)),
		SocketURL: socketOrigin(server) + "/ws/player/" + id, PlayerURL: server + "/player/" + id,
	})}
}

// socketOrigin turns http into ws and https into wss.
func socketOrigin(server string) string { return "ws" + strings.TrimPrefix(server, "http") }

var (
	webAddress = regexp.MustCompile(`(?i)^https?://`)
	videoID    = regexp.MustCompile(`^[\w-]{11}$`)
)

// fetch finds a song by its address or by a search and downloads it.
func (s *Service) fetch(ctx context.Context, query string) (*youtube.VideoInfo, []byte, error) {
	address := query
	if !webAddress.MatchString(query) {
		found, err := s.songs.Search(ctx, query, 1)
		if err != nil {
			return nil, nil, err
		}
		if len(found) == 0 || !videoID.MatchString(found[0].ID) {
			return nil, nil, apperr.New(404, "Lagu tidak ditemukan.")
		}
		address = "https://www.youtube.com/watch?v=" + found[0].ID
	}
	if _, err := s.guard.AssertPublic(ctx, address, []string{"youtube.com", "youtu.be"}); err != nil {
		return nil, nil, err
	}
	info, err := s.songs.Info(ctx, address)
	if err != nil {
		return nil, nil, err
	}
	if seconds := info.Duration.Value; !(seconds > 0 && seconds <= maxSeconds) { // Not even NaN passes.
		return nil, nil, apperr.Newf(422, "Player mendukung lagu hingga %d menit; live stream tidak didukung.", maxSeconds/60)
	}
	audio, err := s.download(ctx, address)
	return info, audio, err
}

func (s *Service) download(ctx context.Context, address string) ([]byte, error) {
	path, err := s.songs.DownloadAudio(ctx, address, youtube.Download{MaxBytes: maxBytes})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := os.Remove(path); err != nil {
			slog.Warn("Could not remove player download temporary file", "error", err)
		}
	}()
	file, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if file.Size() == 0 || file.Size() > maxBytes {
		return nil, apperr.New(422, "Audio kosong atau melebihi batas ukuran player.")
	}
	return os.ReadFile(path)
}
