package youtube

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"testing"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
)

// The real yt-dlp and FFmpeg make a song from files on this machine, which
// shows that our arguments give the tags and the cover we want. Nothing is
// requested from YouTube.
func TestRealTags(t *testing.T) {
	for _, tool := range []string{"yt-dlp", "ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	run := func(name string, arguments ...string) []byte {
		t.Helper()
		output, err := exec.Command(name, arguments...).Output()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return output
	}
	source := t.TempDir()
	run("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", source+"/sound.wav")
	run("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=128x128:duration=1", "-frames:v", "1", source+"/cover.png")
	video := map[string]any{
		"id": "offline", "title": "Video title", "uploader": "Channel name", "upload_date": "20241105", "description": "Description",
		"extractor": "generic", "extractor_key": "Generic", "ext": "wav", "url": "file://" + source + "/sound.wav",
	}
	music := maps.Clone(video)
	maps.Copy(music, map[string]any{
		"track": "Song title", "artist": "Artist", "album": "Album", "album_artist": "Album Artist", "track_number": 3, "disc_number": 1,
		"composer": "Composer", "genre": "Pop", "release_date": "20200102",
		"thumbnails": []any{map[string]any{"id": "cover", "url": "file://" + source + "/cover.png", "ext": "png"}},
	})
	musicTags := map[string]string{
		"title": "Song title", "artist": "Artist", "album": "Album", "album_artist": "Album Artist", "track": "3", "disc": "1",
		"composer": "Composer", "genre": "Pop", "date": "2020", "description": "Description",
	}
	for name, tt := range map[string]struct {
		link   string
		info   map[string]any
		want   map[string]string
		covers int
	}{
		"a video":            {"https://www.youtube.com/watch?v=offline_tag", video, map[string]string{"title": "Video title", "artist": "Channel name", "date": "2024", "description": "Description"}, 0},
		"a song with lyrics": {"https://music.youtube.com/watch?v=offline_tag", music, musicTags, 1},
	} {
		t.Run(name, func(t *testing.T) {
			s := setup(t, `exec yt-dlp --ignore-config --load-info-json "$0.json" --enable-file-urls "$@"`, func(o *Options) {
				o.Client = fakeweb.Web{"lrclib.net": func(w http.ResponseWriter, r *http.Request) {
					entry(map[string]any{"trackName": "Song title", "artistName": "Artist", "albumName": "Album", "duration": 1, "plainLyrics": "One\nTwo"})(w, r)
				}}.Client()
			})
			tt.info["webpage_url"] = tt.link
			if err := os.WriteFile(s.settings.Path+".json", []byte(encoded(tt.info)), 0o644); err != nil {
				t.Fatal(err)
			}
			file, err := s.DownloadAudio(t.Context(), tt.link, Download{})
			if err != nil {
				t.Fatal(err)
			}
			var probe struct {
				Format  struct{ Tags map[string]string }
				Streams []struct {
					Codec string `json:"codec_name"`
					Width int
				}
			}
			if err := json.Unmarshal(run("ffprobe", "-v", "error", "-show_entries", "format_tags:stream=codec_name,width", "-of", "json", file), &probe); err != nil {
				t.Fatal(err)
			}
			got := probe.Format.Tags
			lyric := ""
			maps.DeleteFunc(got, func(name, value string) bool {
				if lyricsTag.MatchString(name) {
					lyric = value
				}
				return lyricsTag.MatchString(name) || slices.Contains([]string{"purl", "comment", "encoder", "synopsis"}, name)
			})
			if !maps.Equal(got, tt.want) {
				t.Errorf("got the tags %q, want %q", got, tt.want)
			}
			if (lyric == "One\nTwo") != (name == "a song with lyrics") {
				t.Errorf("got the lyrics %q", lyric)
			}
			if len(probe.Streams) != 1+tt.covers || probe.Streams[0].Codec != "mp3" || tt.covers > 0 && probe.Streams[1].Width != 128 {
				t.Errorf("got the streams %+v", probe.Streams)
			}
			run("ffmpeg", "-v", "error", "-xerror", "-i", file, "-map", "0:a:0", "-f", "null", "-") // Still playable.
			if left := files(t, s); len(left) != 1 {
				t.Errorf("left %q", left)
			}
		})
	}
}
