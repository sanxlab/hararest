package youtube

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/proc"
)

// ytmusic reads the times that YouTube Music itself shows for a video. It
// never estimates a time from the length of the audio.
type ytmusic struct {
	source
	helper                     *homehelper.Helper
	python, script, cookiePath string
}

func newYTMusic(options Options) *ytmusic {
	return &ytmusic{
		source: newSource("YouTube Music timed lyrics", 15), helper: options.Helper,
		python: options.Python, script: options.LyricsScript, cookiePath: options.Settings.CookiePath,
	}
}

func (y *ytmusic) lookup(ctx context.Context, link *url.URL, duration float64) *lyrics {
	id := link.Query().Get("v")
	if link.Path != "/watch" || !videoID.MatchString(id) || !plausible(duration) {
		y.log("invalid_input")
		return nil
	}
	words, err := y.find(ctx, fmt.Sprint(id, " ", duration), func() (*lyrics, error) { return y.ask(ctx, id, duration) })
	y.explain(ctx, err)
	return words
}

// Why YouTube Music may have no times. Other reasons do not get into the log.
var emptyReasons = []any{
	"watch_invalid", "video_mismatch", "lyrics_ref_missing", "lyrics_ref_invalid", "no_lyrics", "untimed", "invalid_lines",
}

func (y *ytmusic) ask(ctx context.Context, id string, duration float64) (*lyrics, error) {
	output, err := y.fetch(ctx, id)
	if err != nil {
		return nil, err
	}
	var answer struct {
		VideoID string
		Lines   []struct {
			TimeMs *float64
			Text   *string
		}
		Reason any
	}
	if json.Unmarshal(output, &answer) != nil || answer.VideoID != id || answer.Lines == nil {
		return nil, errUnusable
	}
	if len(answer.Lines) == 0 {
		if slices.Contains(emptyReasons, answer.Reason) {
			y.log("empty", "detail", answer.Reason)
		} else {
			y.log("empty")
		}
		return nil, nil
	}
	times := timeline{duration: duration}
	for _, line := range answer.Lines {
		if line.TimeMs == nil || *line.TimeMs != math.Trunc(*line.TimeMs) || line.Text == nil || strings.Contains(*line.Text, "\x00") ||
			!times.put(int(*line.TimeMs), strings.ReplaceAll(clean(*line.Text), "\n", " ")) {
			return nil, errUnusable
		}
	}
	words, ok := times.lyrics()
	if !ok || times.moments() == 0 {
		return nil, errUnusable
	}
	y.log("found")
	return words, nil
}

func (y *ytmusic) fetch(ctx context.Context, id string) ([]byte, error) {
	const maxBytes = 256 << 10
	if y.helper.Configured() {
		return y.helper.Get(ctx, "/lyrics/"+id, 18*time.Second, maxBytes)
	}
	script, err := filepath.Abs(y.script)
	if err != nil {
		return nil, err
	}
	output, err := proc.Run(ctx, proc.Command{
		Path: y.python, Args: []string{script, id}, Env: []string{"HARAREST_YTMUSIC_COOKIE_PATH=" + y.cookiePath},
		Timeout: 15 * time.Second, MaxOutput: maxBytes,
	})
	return output.Stdout, err
}
