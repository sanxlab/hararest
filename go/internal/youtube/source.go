package youtube

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"

	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/web"
)

// source asks one provider of lyrics about one song at a time and remembers
// its answers. Its log never shows songs, URLs or what the provider sent.
type source struct {
	name  string // In the log.
	queue *limiter.Limiter

	lock    sync.Mutex
	answers []answer // Oldest first.
}

type answer struct {
	key     string
	words   *lyrics // nil when the provider has none.
	expires time.Time
}

// errUnusable means that a provider answered, but not with an answer about the
// song. Only real answers are remembered.
var errUnusable = errors.New("unusable answer about lyrics")

func newSource(name string, maxQueued int) source {
	return source{name: name, queue: limiter.New(1, maxQueued, time.Hour)}
}

func (s *source) log(reason string, details ...any) {
	slog.Info(s.name, append([]any{"reason", reason}, details...)...)
}

// explain logs why there is no answer.
func (s *source) explain(ctx context.Context, err error) {
	switch {
	case err == nil:
	case ctx.Err() != nil:
		s.log("cancelled")
	case errors.Is(err, limiter.ErrBusy):
		s.log("queue_full")
	case errors.Is(err, errUnusable):
		s.log("invalid_response")
	default:
		s.log("request_failed")
	}
}

// find answers from memory or else with ask, once its turn has come.
func (s *source) find(ctx context.Context, key string, ask func() (*lyrics, error)) (words *lyrics, err error) {
	if words, known := s.recall(key); known {
		return words, nil
	}
	err = s.queue.Do(ctx, func() (err error) {
		words, err = s.resolve(key, ask)
		return err
	})
	return words, err
}

// resolve is find without the queue. Somebody ahead in the queue may have
// asked about the same song, so it also tries the memory first.
func (s *source) resolve(key string, ask func() (*lyrics, error)) (*lyrics, error) {
	if words, known := s.recall(key); known {
		return words, nil
	}
	words, err := ask()
	if err == nil {
		s.remember(key, words)
	}
	return words, err
}

func (s *source) recall(key string) (words *lyrics, known bool) {
	s.lock.Lock()
	defer s.lock.Unlock()
	i := slices.IndexFunc(s.answers, func(a answer) bool { return a.key == key && time.Now().Before(a.expires) })
	if i < 0 {
		return nil, false
	}
	s.log("cache_hit", "found", s.answers[i].words != nil)
	return s.answers[i].words, true
}

func (s *source) remember(key string, words *lyrics) {
	valid := 6 * time.Hour
	if words == nil {
		valid = 5 * time.Minute // Somebody may add the song.
	}
	s.lock.Lock()
	defer s.lock.Unlock()
	s.answers = slices.DeleteFunc(s.answers, func(a answer) bool { return a.key == key })
	if len(s.answers) == 128 {
		s.answers = slices.Delete(s.answers, 0, 1)
	}
	s.answers = append(s.answers, answer{key, words, time.Now().Add(valid)})
}

// key identifies a song however its names are written.
func (s song) key() string {
	return fmt.Sprintf("%q %v", [...]string{normalized(s.title), normalized(s.artist), normalized(s.album)}, s.duration)
}

// searchable reports whether a source can be asked about the song.
func (s song) searchable() bool {
	return trim(s.title) != "" && s.artist != "" && web.Length(s.title) <= 300 && web.Length(s.artist) <= 300 && web.Length(s.album) <= 300 &&
		plausible(s.duration)
}

func plausible(duration float64) bool { return duration >= 1 && duration <= 3600 }

// normalized makes names comparable that differ in case, width or punctuation.
func normalized(name string) string {
	name = cases.Lower(language.Und).String(norm.NFKC.String(name))
	return strings.Join(strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }), " ")
}
