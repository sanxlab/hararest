package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// lrclib asks lrclib.net, a free database. It keeps a pause between requests
// and stays away for as long as the service asks.
type lrclib struct {
	source
	client *netguard.Client
	// Only the lookup whose turn it is uses these.
	next, blocked time.Time
}

func newLRCLIB(client *netguard.Client) *lrclib {
	return &lrclib{source: newSource("YouTube Music lyrics lookup", math.MaxInt), client: client}
}

// lookup returns nil without an error when the service has no lyrics.
func (l *lrclib) lookup(ctx context.Context, track song) (*lyrics, error) {
	if !track.searchable() {
		l.log("invalid_metadata")
		return nil, errUnusable
	}
	words, err := l.find(ctx, track.rounded().key(), func() (*lyrics, error) { return l.ask(ctx, track) })
	if err != nil && ctx.Err() != nil {
		l.log("cancelled")
	}
	return words, err
}

func (s song) rounded() song {
	s.duration = math.Round(s.duration)
	return s
}

func (l *lrclib) ask(ctx context.Context, track song) (*lyrics, error) {
	l.log("cache_miss")
	if time.Now().Before(l.blocked) {
		l.log("cooldown")
		return nil, errUnusable
	}
	response, err := l.fetch(ctx, track)
	if err == nil {
		return l.read(response, track)
	}
	if netguard.StatusOf(err) != http.StatusNotFound {
		return nil, err
	}
	// Some singles list only the lead artist. Everything else must still match.
	artists := conjunction.Split(track.artist, -1)
	if len(artists) != 2 || trim(artists[0]) == "" || trim(artists[1]) == "" || track.album == "" || normalized(track.album) != normalized(track.title) {
		return nil, nil
	}
	lead := track
	lead.artist = trim(artists[0])
	words, err := l.resolve(lead.rounded().key(), func() (*lyrics, error) { return l.ask(ctx, lead) })
	l.log("lead_artist_fallback", "found", words != nil)
	if words == nil && err == nil {
		err = errUnusable // The full credit may still be added.
	}
	return words, err
}

var conjunction = regexp.MustCompile(blank + `+&` + blank + `+`)

// fetch gets the record of a song. A failure that may pass gets a second try.
func (l *lrclib) fetch(ctx context.Context, track song) (*netguard.Response, error) {
	query := []string{"track_name", track.title, "artist_name", track.artist, "duration", strconv.FormatFloat(track.duration, 'f', -1, 64)}
	if track.album != "" {
		query = append(query, "album_name", track.album)
	}
	for attempt := 1; ; attempt++ {
		if err := l.pause(ctx); err != nil {
			return nil, err
		}
		response, err := l.client.Do(ctx, netguard.Request{
			URL: "https://lrclib.net/api/get?" + netguard.Query(query...),
			Header: map[string]string{
				"Accept": "application/json", "Accept-Language": "*", "User-Agent": "Hararest/1.0 (https://github.com/sanxlab/hararest)",
			},
			Timeout: 6 * time.Second, MaxBytes: 256 << 10,
		})
		l.next = time.Now().Add(300 * time.Millisecond)
		if err == nil || ctx.Err() != nil {
			return response, err
		}
		reason, passing := l.judge(err)
		retrying := passing && attempt == 1
		details := []any{"attempt", attempt, "retrying", retrying}
		if status := netguard.StatusOf(err); status != 0 {
			details = append(details, "httpStatus", status)
		}
		l.log(reason, details...)
		if !retrying {
			return nil, err
		}
	}
}

func (l *lrclib) pause(ctx context.Context) error {
	until := l.next
	if l.blocked.After(until) {
		until = l.blocked
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(until)):
		return nil
	}
}

// judge names a failure and says whether it may pass within seconds.
func (l *lrclib) judge(err error) (reason string, passing bool) {
	failure, answered := errors.AsType[*netguard.StatusError](err)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "network_timeout", true
	case errors.Is(err, netguard.ErrTooLarge):
		return "response_too_large", false
	case !answered || failure.Status < 400: // This service never redirects.
		return "network_error", true
	case failure.Status == http.StatusNotFound:
		return "not_found", false
	case failure.Status == http.StatusTooManyRequests || failure.Status == http.StatusServiceUnavailable:
		wait := retryAfter(failure.Header.Get("Retry-After"))
		l.blocked = time.Now().Add(wait + rand.N(100*time.Millisecond))
		return "http_error", wait <= 2*time.Second
	}
	return "http_error", failure.Status == 500 || failure.Status == 502 || failure.Status == 504
}

// retryAfter reads how long a service wants to be left alone.
func retryAfter(header string) time.Duration {
	wait := 30 * time.Second
	if seconds, err := strconv.ParseFloat(trim(header), 64); err == nil && seconds >= 0 && seconds < 1e9 {
		wait = time.Duration(seconds * float64(time.Second))
	} else if date, err := http.ParseTime(header); err == nil {
		wait = time.Until(date)
	}
	return max(wait, time.Second)
}

type lrclibRecord struct {
	TrackName, ArtistName     string
	AlbumName                 *string
	Duration                  float64
	Instrumental              *bool
	PlainLyrics, SyncedLyrics string
}

func (r lrclibRecord) complete() bool {
	return r.TrackName != "" && web.Length(r.TrackName) <= 300 && r.ArtistName != "" && web.Length(r.ArtistName) <= 300 &&
		r.AlbumName != nil && web.Length(*r.AlbumName) <= 300 && plausible(r.Duration) && r.Instrumental != nil &&
		web.Length(r.PlainLyrics) <= maxLyricsBytes && web.Length(r.SyncedLyrics) <= maxLyricsBytes
}

func (l *lrclib) read(response *netguard.Response, track song) (*lyrics, error) {
	if !strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "application/json") {
		l.log("wrong_content_type")
		return nil, errUnusable
	}
	var record lrclibRecord
	err := response.JSON(&record)
	if _, broken := errors.AsType[*json.SyntaxError](err); broken {
		l.log("invalid_json")
		return nil, errUnusable
	} else if err != nil || !record.complete() {
		l.log("invalid_record")
		return nil, errUnusable
	}
	title := normalized(record.TrackName) == normalized(track.title)
	artist := normalized(record.ArtistName) == normalized(track.artist)
	duration := math.Abs(record.Duration-track.duration) <= 2
	album := track.album == "" || normalized(*record.AlbumName) == normalized(track.album)
	if !title || !artist || !duration || !album {
		l.log("metadata_mismatch", "titleMatches", title, "artistMatches", artist, "durationMatches", duration, "albumMatches", album)
		return nil, errUnusable
	}
	if *record.Instrumental {
		l.log("instrumental")
		return nil, nil
	}
	words := record.lyrics()
	if words == nil {
		l.log("no_lyrics")
	} else {
		l.log("found", "synchronized", words.timed())
	}
	return words, nil
}

var (
	shiftedTimes = regexp.MustCompile(`(?i)\[offset:` + blank + `*[+-]?[1-9]\d*\]`)
	wordStamp    = regexp.MustCompile(`<\d{1,3}:\d{2}(?:\.\d{1,3})?>`)
	looseStamps  = regexp.MustCompile(`^(?:` + blank + `*\[\d+:\d+(?:\.\d+)?\])+` + blank + `*`)
)

// lyrics returns the best a record has: lines with sound times, else the plain
// text, else the lines without their times.
func (r lrclibRecord) lyrics() *lyrics {
	lrc := clean(r.SyncedLyrics)
	if lines := r.timedLines(lrc); lines != nil {
		return &lyrics{lrc, lines}
	}
	text := r.PlainLyrics
	if text == "" {
		var words []string
		for line := range strings.SplitSeq(lrc, "\n") {
			if times := looseStamps.FindString(line); times != "" {
				words = append(words, line[len(times):])
			}
		}
		text = strings.Join(words, "\n")
	}
	if text = clean(text); text == "" || len(text) > maxLyricsBytes {
		return nil
	}
	return &lyrics{text: text}
}

func (r lrclibRecord) timedLines(lrc string) []timedLine {
	if len(lrc) > maxLyricsBytes || shiftedTimes.MatchString(lrc) {
		return nil
	}
	times := timeline{duration: r.Duration}
	for line := range strings.SplitSeq(lrc, "\n") {
		prefix := stamps.FindString(line)
		if !times.add(prefix, wordStamp.ReplaceAllString(trim(line[len(prefix):]), "")) {
			return nil
		}
	}
	if times.moments() == 0 {
		return nil
	}
	return times.sorted()
}
