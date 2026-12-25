package youtube

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
)

// tagged makes an MP3 file with a small tag of some ID3v2 version.
func tagged(version, flags byte) []byte {
	const frame = "TIT2\x00\x00\x00\x05\x00\x00\x00Lagu"
	return append([]byte{'I', 'D', '3', version, 0, flags, 0, 0, 0, byte(len(frame))}, frame+"AUDIO AUDIO AUDIO"...)
}

// newFrames returns the frames in front of the tag that tagged made, and
// checks that everything after them is as it was.
func newFrames(t *testing.T, file, original []byte) (names []string) {
	t.Helper()
	tagged := bytes.HasPrefix(original, []byte("ID3"))
	version, rest := byte(3), original
	if tagged {
		version, rest = original[3], original[10:]
	}
	number := func(b []byte, bits int) int {
		return int(b[0])<<(3*bits) | int(b[1])<<(2*bits) | int(b[2])<<bits | int(b[3])
	}
	added, found := bytes.CutSuffix(file[10:], rest)
	if !found || !bytes.HasPrefix(file, []byte{'I', 'D', '3', version, 0, 0}) {
		t.Fatalf("the old tag or the audio changed: %q", file)
	}
	old := 0
	if tagged {
		old = number(original[6:10], 7)
	}
	if size := number(file[6:10], 7); size != len(added)+old {
		t.Errorf("the tag says it has %d bytes, not %d", size, len(added)+old)
	}
	for len(added) > 0 {
		size := binary.BigEndian.Uint32(added[4:8])
		if version == 4 {
			size = uint32(number(added[4:8], 7))
		}
		names = append(names, string(added[:4]))
		added = added[10+size:]
	}
	return names
}

func TestEnrichment(t *testing.T) {
	const (
		tags   = `{"format":{"duration":"180.500000","tags":{"title":"Lagu Kita","artist":"Penyanyi - Topic","album":"Album Satu"}}}`
		nobody = `{"videoId":"dQw4w9WgXcQ","lines":[]}`
		timed  = `{"videoId":"dQw4w9WgXcQ","lines":[{"timeMs":1000,"text":"x"}]}`
		kept   = "YouTube Music lyrics unavailable; keeping audio without additional lyrics."
		not    = "YouTube Music lyrics not embedded"
	)
	both, words := []string{"USLT", "SYLT"}, entry(map[string]any{"syncedLyrics": timedLRC})
	type details = map[string]any
	for name, tt := range map[string]struct {
		link, probe, ytmusic, kugou string
		lrclib                      http.HandlerFunc
		file                        []byte
		want                        []string // The new frames.
		message                     string
		details                     details
	}{
		"LRCLIB":           {probe: tags, lrclib: words, want: both, message: "YouTube Music lyrics embedded", details: details{"source": "lrclib", "synchronized": true}},
		"times beat text":  {probe: tags, lrclib: entry(nil), ytmusic: timed, want: both, message: "YouTube Music lyrics embedded", details: details{"source": "youtube_music", "synchronized": true}},
		"last source":      {probe: tags, lrclib: status(500), ytmusic: nobody, kugou: "[00:01]a\n[00:02]b", want: both, message: "YouTube Music lyrics embedded", details: details{"source": "kugou", "synchronized": true}},
		"text without":     {probe: tags, lrclib: entry(nil), ytmusic: "broken", want: []string{"USLT"}, message: "YouTube Music lyrics embedded", details: details{"source": "lrclib", "synchronized": false}},
		"fallback":         {probe: tags, lrclib: status(500), ytmusic: timed, want: both, message: "YouTube Music lyrics fallback needed", details: details{"reason": "lrclib_failed"}},
		"none":             {probe: tags, lrclib: status(404), ytmusic: nobody, message: not, details: details{"stage": "kugou_lookup", "reason": "not_available"}},
		"other site":       {link: video, message: "YouTube Music lyrics skipped", details: details{"reason": "not_youtube_music"}},
		"already there":    {probe: strings.Replace(tags, `"title"`, `"lyrics-eng":"La","title"`, 1), message: "YouTube Music lyrics skipped", details: details{"reason": "already_embedded"}},
		"blank lyrics":     {probe: strings.Replace(tags, `"title"`, `"LYRICS":" ","title"`, 1), lrclib: words, want: both, message: "YouTube Music lyrics embedded", details: details{"source": "lrclib", "synchronized": true}},
		"no artist":        {probe: strings.Replace(tags, "Penyanyi - Topic", " ", 1), message: not, details: details{"stage": "probe", "reason": "missing_track_metadata"}},
		"no tags":          {probe: `{"format":{"duration":"180.5"}}`, message: not, details: details{"stage": "probe", "reason": "missing_track_metadata"}},
		"broken probe":     {probe: "private", message: kept, details: details{"stage": "probe", "reason": "invalid_response"}},
		"failed probe":     {probe: "\nEND\nexit 1\ncat <<'END'", message: kept, details: details{"stage": "probe", "reason": "probe_failed"}},
		"ID3v2.4":          {probe: tags, lrclib: words, file: tagged(4, 0), want: both, message: "YouTube Music lyrics embedded", details: details{"source": "lrclib", "synchronized": true}},
		"no tag yet":       {probe: tags, lrclib: words, file: []byte("\xff\xfbAUDIO AUDIO"), want: both, message: "YouTube Music lyrics embedded", details: details{"source": "lrclib", "synchronized": true}},
		"ID3v2.2":          {probe: tags, lrclib: words, file: tagged(2, 0), message: not, details: details{"stage": "embed", "reason": "unsupported_tag_or_size_limit"}},
		"unsynchronised":   {probe: tags, lrclib: words, file: tagged(3, 0x80), message: not, details: details{"stage": "embed", "reason": "unsupported_tag_or_size_limit"}},
		"tag past the end": {probe: tags, lrclib: words, file: []byte("ID3\x03\x00\x00\x00\x00\x7f\x7fAUDIO"), message: not, details: details{"stage": "embed", "reason": "unsupported_tag_or_size_limit"}},
		"hardly a file":    {probe: tags, lrclib: words, file: []byte("AUDIO"), message: kept, details: details{"stage": "embed", "reason": "embed_failed"}},
	} {
		t.Run(name, func(t *testing.T) {
			log := record(t)
			ffprobe := program(t, "ffprobe", quoted(tt.probe))
			t.Setenv("PATH", filepath.Dir(ffprobe)+":"+os.Getenv("PATH"))
			original := tt.file
			if original == nil {
				original = tagged(3, 0)
			}
			s := setup(t, `cp "$0.mp3" "$(file mp3)"; file mp3`, func(o *Options) {
				o.Python = program(t, "python", quoted(tt.ytmusic))
				o.Client = fakeweb.Web{"lrclib.net": tt.lrclib, "lyrics.kugou.com": func(w http.ResponseWriter, r *http.Request) {
					answer := map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(tt.kugou))}
					if r.URL.Path == "/search" {
						answer = map[string]any{"candidates": []any{map[string]any{"id": "1", "accesskey": "a", "song": "Lagu Kita", "singer": "Penyanyi", "duration": 180500}}}
					}
					text(encoded(answer))(w, r)
				}}.Client()
			})
			if err := os.WriteFile(s.settings.Path+".mp3", original, 0o644); err != nil {
				t.Fatal(err)
			}
			link := tt.link
			if link == "" {
				link = watch
			}
			file, err := s.DownloadAudio(t.Context(), link, Download{})
			if err != nil {
				t.Fatal(err)
			}
			content := []byte(read(t, file))
			if tt.want == nil && !bytes.Equal(content, original) {
				t.Errorf("the file changed to %q", content)
			} else if tt.want != nil {
				if got := newFrames(t, content, original); !slices.Equal(got, tt.want) {
					t.Errorf("got the frames %q, want %q", got, tt.want)
				}
			}
			if left := files(t, s); len(left) != 1 {
				t.Errorf("left %q", left)
			}
			log.expect(t, tt.message, tt.details)
			log.refuse(t, "Lagu", "Penyanyi", "private", "dQw4", s.settings.TmpDir)
			wanted := []string{"-v", "error", "-show_entries", "format=duration:format_tags", "-of", "json", file}
			if got := calls(t, ffprobe); tt.link == "" && (len(got) != 1 || !slices.Equal(got[0], wanted)) || tt.link != "" && len(got) > 0 {
				t.Errorf("ffprobe got %q, want %q", got, wanted)
			}
		})
	}
}

func TestLyricsFrames(t *testing.T) {
	file := filepath.Join(t.TempDir(), "song.mp3")
	write := func(content []byte) {
		t.Helper()
		if err := os.WriteFile(file, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	original := tagged(3, 0)
	const added = "USLT\x00\x00\x00\x10\x00\x00" + "\x01und\xff\xfe\x00\x00" + "\xff\xfeA\x00\xfe\x4e\x0a\x00" +
		"SYLT\x00\x00\x00\x1c\x00\x00" + "\x01und\x02\x01\xff\xfe\x00\x00" + "\xff\xfeA\x00\x00\x00\x00\x00\x04\xd2" + "\xff\xfe\x00\x00\x00\x01\x02\x03"
	words := &lyrics{text: "A\u4efe\n", lines: []timedLine{{1234, "A"}, {0x010203, ""}}}
	for room, want := range map[int]bool{len(added): true, len(added) - 1: false} {
		write(original)
		done, err := embed(file, words, int64(len(original)+room))
		if done != want || err != nil {
			t.Fatalf("embed() = %v, %v with %d bytes of room", done, err, room)
		}
		wanted := string(original)
		if want {
			wanted = "ID3\x03\x00\x00\x00\x00\x00" + string([]byte{original[9] + byte(len(added))}) + added + string(original[10:])
		}
		if got := read(t, file); got != wanted {
			t.Errorf("got\n%q, want\n%q", got, wanted)
		}
	}
	// A large frame shows how each version writes sizes.
	for _, version := range []byte{3, 4} {
		original := tagged(version, 0)
		write(original)
		if done, err := embed(file, &lyrics{text: strings.Repeat("x", 40_000)}, 1<<20); !done || err != nil {
			t.Fatalf("embed() = %v, %v", done, err)
		}
		if got := newFrames(t, []byte(read(t, file)), original); !slices.Equal(got, []string{"USLT"}) {
			t.Errorf("ID3v2.%d: got the frames %q", version, got)
		}
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file has the mode %v, %v", info.Mode(), err)
	}
}

func TestLyricsWithoutFFprobe(t *testing.T) {
	log := record(t)
	t.Setenv("PATH", t.TempDir())
	finder := newLyricsFinder(Options{Client: fakeweb.Web{}.Client(), Helper: noHelper})
	if err := finder.enrich(t.Context(), "song.mp3", watch, 1<<20); err != nil {
		t.Error(err)
	}
	log.expect(t, "YouTube Music lyrics unavailable; keeping audio without additional lyrics.", map[string]any{"stage": "probe", "reason": "binary_missing"})
}

// A request that ends while lyrics are looked up must not leave a file.
func TestLyricsStopWhenTheClientLeaves(t *testing.T) {
	log := record(t)
	ffprobe := program(t, "ffprobe", quoted(`{"format":{"duration":"180.5","tags":{"title":"Lagu Kita","artist":"Penyanyi"}}}`))
	t.Setenv("PATH", filepath.Dir(ffprobe)+":"+os.Getenv("PATH"))
	ctx, leave := context.WithCancel(t.Context())
	s := setup(t, `printf audio > "$(file mp3)"; file mp3`, func(o *Options) {
		o.Client = fakeweb.Web{"lrclib.net": func(http.ResponseWriter, *http.Request) { leave(); time.Sleep(50 * time.Millisecond) }}.Client()
	})
	if file, err := s.DownloadAudio(ctx, watch, Download{}); err == nil {
		t.Errorf("DownloadAudio() = %s", file)
	}
	if left := files(t, s); len(left) > 0 {
		t.Errorf("left %q", left)
	}
	log.expect(t, "YTDL download failed", map[string]any{"format": "audio", "reason": "cancelled"})
}
