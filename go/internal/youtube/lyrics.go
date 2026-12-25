package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/proc"
)

// lyrics are the words of a song.
type lyrics struct {
	text  string      // With times in the LRC format when there are lines.
	lines []timedLine // By time; none when only the text is known.
}

type timedLine struct {
	at   int // Milliseconds from the start.
	text string
}

func (l *lyrics) timed() bool { return l != nil && len(l.lines) > 0 }

// song is what the sources know a recording by.
type song struct {
	title, artist, album string
	duration             float64 // Seconds.
}

// lyricsFinder adds lyrics to songs from YouTube Music.
type lyricsFinder struct {
	lrclib  *lrclib
	ytmusic *ytmusic
	kugou   *kugou
}

func newLyricsFinder(options Options) *lyricsFinder {
	return &lyricsFinder{newLRCLIB(options.Client), newYTMusic(options), newKugou(options.Client)}
}

const notEmbedded = "YouTube Music lyrics not embedded"

// enrich puts lyrics into an MP3 file. They are optional: when there are none
// or something fails, the audio stays as it is. Only the end of ctx is an
// error.
func (f *lyricsFinder) enrich(ctx context.Context, file, link string, maxBytes int64) error {
	// Only YouTube Music gives the exact title, artist and length of a song.
	target, err := netguard.ParseURL(link)
	if err != nil || !strings.EqualFold(target.Hostname(), "music.youtube.com") {
		slog.Info("YouTube Music lyrics skipped", "reason", "not_youtube_music")
		return nil
	}
	slog.Info("YouTube Music lyrics enrichment started")
	track, ok := identify(ctx, file)
	if !ok {
		return ctx.Err()
	}
	words, source := f.find(ctx, track, target)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if words == nil {
		slog.Info(notEmbedded, "stage", "kugou_lookup", "reason", "not_available")
		return nil
	}
	embedded, err := embed(file, words, maxBytes)
	switch {
	case err != nil:
		logKept("embed", err)
	case !embedded:
		slog.Warn(notEmbedded, "stage", "embed", "reason", "unsupported_tag_or_size_limit")
	default:
		slog.Info("YouTube Music lyrics embedded", "source", source, "synchronized", words.timed())
	}
	return ctx.Err()
}

// find prefers lyrics with times. The first source also knows some without,
// which are better than none.
func (f *lyricsFinder) find(ctx context.Context, track song, link *url.URL) (words *lyrics, source string) {
	words, err := f.lrclib.lookup(ctx, track)
	if words.timed() || ctx.Err() != nil {
		return words, "lrclib"
	}
	if err != nil {
		slog.Info("YouTube Music lyrics fallback needed", "reason", "lrclib_failed")
	}
	if timed := f.ytmusic.lookup(ctx, link, track.duration); timed != nil {
		return timed, "youtube_music"
	}
	if timed := f.kugou.lookup(ctx, track); timed != nil {
		return timed, "kugou"
	}
	return words, "lrclib"
}

var (
	lyricsTag   = regexp.MustCompile(`(?i)^lyrics(?:-|$)`)
	topicSuffix = regexp.MustCompile(`(?i)` + blank + `*[-–—]` + blank + `*Topic$`)
)

// identify reads the tags of a file. It is false when the file cannot get
// lyrics or already has them.
func identify(ctx context.Context, file string) (track song, ok bool) {
	var answer struct {
		Format struct {
			Duration string
			Tags     map[string]string
		}
	}
	output, err := proc.Run(ctx, proc.Command{
		Path: "ffprobe", Args: []string{"-v", "error", "-show_entries", "format=duration:format_tags", "-of", "json", file},
		Timeout: 15 * time.Second, MaxOutput: 256 << 10,
	})
	if err == nil {
		err = json.Unmarshal(output.Stdout, &answer)
	}
	if ctx.Err() != nil {
		return song{}, false
	} else if err != nil {
		logKept("probe", err)
		return song{}, false
	}
	tags := answer.Format.Tags
	if trim(tags["title"]) == "" || trim(tags["artist"]) == "" {
		slog.Warn(notEmbedded, "stage", "probe", "reason", "missing_track_metadata")
		return song{}, false
	}
	for name, value := range tags {
		if lyricsTag.MatchString(name) && trim(value) != "" {
			slog.Info("YouTube Music lyrics skipped", "reason", "already_embedded")
			return song{}, false
		}
	}
	duration, _ := strconv.ParseFloat(answer.Format.Duration, 64) // No source takes a song without one.
	artist := trim(topicSuffix.ReplaceAllString(tags["artist"], ""))
	return song{tags["title"], artist, tags["album"], duration}, true
}

func logKept(stage string, err error) {
	reason := stage + "_failed"
	if failure, ok := errors.AsType[*proc.Error](err); ok && failure.Missing {
		reason = "binary_missing"
	} else if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		reason = "invalid_response"
	}
	slog.Warn("YouTube Music lyrics unavailable; keeping audio without additional lyrics.", "stage", stage, "reason", reason)
}
