package youtube

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// kugou asks a Chinese music service, which has times for many songs that the
// other sources lack.
type kugou struct {
	source
	client *netguard.Client
}

func newKugou(client *netguard.Client) *kugou {
	return &kugou{newSource("KuGou timed lyrics", 15), client}
}

func (k *kugou) lookup(ctx context.Context, track song) *lyrics {
	if !track.searchable() || normalized(track.title) == "" || normalized(track.artist) == "" {
		k.log("invalid_input")
		return nil
	}
	words, err := k.find(ctx, track.key(), func() (*lyrics, error) { return k.ask(ctx, track) })
	k.explain(ctx, err)
	return words
}

type kugouSong struct {
	ID, AccessKey, Song, Singer string
	Duration                    float64 // Whole milliseconds.
}

var (
	kugouID  = regexp.MustCompile(`^\d{1,30}$`)
	kugouKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
)

func (s kugouSong) complete() bool {
	return kugouID.MatchString(s.ID) && kugouKey.MatchString(s.AccessKey) && s.Song != "" && web.Length(s.Song) <= 300 &&
		s.Singer != "" && web.Length(s.Singer) <= 300 && s.Duration == math.Trunc(s.Duration) && s.Duration >= 1000 && s.Duration <= 3_602_000
}

func (s kugouSong) is(track song) bool {
	return normalized(s.Song) == normalized(track.title) && normalized(s.Singer) == normalized(track.artist) &&
		math.Abs(s.Duration-track.duration*1000) <= 2000
}

func (k *kugou) ask(ctx context.Context, track song) (*lyrics, error) {
	found := struct {
		Status     int
		Candidates []json.RawMessage
	}{Status: 200}
	err := k.fetch(ctx, &found, "search", "ver", "1", "man", "yes", "client", "pc",
		"keyword", track.artist+" - "+track.title, "duration", strconv.FormatFloat(math.Round(track.duration*1000), 'f', -1, 64))
	if err != nil {
		return nil, err
	}
	if found.Status != 200 || found.Candidates == nil {
		return nil, errUnusable
	}
	files := 0
	for _, raw := range found.Candidates[:min(len(found.Candidates), 10)] {
		var candidate kugouSong
		if json.Unmarshal(raw, &candidate) != nil || !candidate.complete() {
			err = errUnusable // It may have been the song, unless another one is.
			continue
		}
		if !candidate.is(track) {
			continue
		}
		if files++; files > 3 {
			break
		}
		words, err := k.download(ctx, candidate, track.duration)
		if err != nil {
			return nil, err
		}
		if words != nil {
			k.log("found")
			return words, nil
		}
	}
	if err == nil {
		k.log("empty")
	}
	return nil, err
}

func (k *kugou) download(ctx context.Context, candidate kugouSong, duration float64) (*lyrics, error) {
	file := struct {
		Status  int
		Content string
	}{Status: 200}
	err := k.fetch(ctx, &file, "download", "ver", "1", "client", "pc", "id", candidate.ID, "accesskey", candidate.AccessKey, "fmt", "lrc", "charset", "utf8")
	if err != nil {
		return nil, err
	}
	content, err := base64.StdEncoding.Strict().DecodeString(file.Content)
	if err != nil || file.Status != 200 || strings.ContainsAny(file.Content, "\r\n") || len(content) > maxLyricsBytes ||
		!utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return nil, errUnusable
	}
	return readKugou(string(content), duration)
}

// fetch decodes an answer into target.
func (k *kugou) fetch(ctx context.Context, target any, endpoint string, query ...string) error {
	response, err := k.client.Do(ctx, netguard.Request{
		URL:     "https://lyrics.kugou.com/" + endpoint + "?" + netguard.Query(query...),
		Header:  map[string]string{"Accept": "application/json", "User-Agent": "Hararest/1.0"},
		Timeout: 5 * time.Second, MaxBytes: 256 << 10,
	})
	if err != nil {
		return err
	}
	if !utf8.Valid(response.Body) || response.JSON(target) != nil {
		return errUnusable
	}
	return nil
}

var (
	offsetLine      = regexp.MustCompile(`(?i)^` + blank + `*\[offset:`)
	zeroOffset      = regexp.MustCompile(`(?i)^\[offset:[+-]?0+\]$`)
	malformedStamp  = regexp.MustCompile(`^` + blank + `*\[[+-]?\d`)
	informationLine = regexp.MustCompile(`^` + blank + `*\[[A-Za-z][A-Za-z0-9_-]*:[^\]\r\n]*\]` + blank + `*$`)
	kugouWordStamp  = regexp.MustCompile(`<\d{1,3}:[0-5]\d(?:\.\d{1,3})?>`)
)

// readKugou is strict: one line that is odd makes all times doubtful. It
// returns nil for lyrics without times.
func readKugou(lrc string, duration float64) (*lyrics, error) {
	lines := strings.Split(clean(lrc), "\n")
	if len(lines) > maxLyricsLines {
		return nil, errUnusable
	}
	times := timeline{duration: duration}
	untimed := false
	for _, line := range lines {
		prefix := stamps.FindString(line)
		switch {
		case prefix != "":
			if !times.add(prefix, trim(kugouWordStamp.ReplaceAllString(line[len(prefix):], ""))) {
				return nil, errUnusable
			}
		case offsetLine.MatchString(line):
			if !zeroOffset.MatchString(trim(line)) {
				return nil, errUnusable
			}
		case malformedStamp.MatchString(line):
			return nil, errUnusable
		case trim(line) != "" && !informationLine.MatchString(line):
			untimed = true
		}
	}
	if untimed && len(times.lines) > 0 {
		return nil, errUnusable
	}
	if times.moments() < 2 {
		return nil, nil
	}
	words, ok := times.lyrics()
	if !ok {
		return nil, errUnusable
	}
	return words, nil
}
