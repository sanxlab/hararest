package youtube

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/proc"
)

// Download says where a file goes and how large it may be.
type Download struct {
	Directory string // Settings.TmpDir when empty.
	MaxBytes  int64  // The usual limit when 0.
}

const maxFileBytes = 256 << 20

// recipe is how yt-dlp makes one kind of file.
type recipe struct {
	format, extension     string
	selection, processing []string
	finish                func(file string, maxBytes int64) error
}

// DownloadVideo returns the path of a new MP4 file that the caller removes.
func (s *Service) DownloadVideo(ctx context.Context, url, quality string, options Download) (string, error) {
	return s.download(ctx, url, options, recipe{
		format: "video", extension: ".mp4", selection: selection(quality),
		processing: []string{
			"--merge-output-format", "mp4", "--recode-video", "mp4", "--postprocessor-args",
			"ffmpeg:-c:v libx264 -profile:v main -level 3.1 -preset veryfast -crf 23 -pix_fmt yuv420p -c:a aac -b:a 128k -movflags +faststart",
		},
		finish: func(string, int64) error { return nil },
	})
}

// selection chooses the streams for a quality. "360p" means the short side of
// the frame: 640x360 for landscape video and 360x640 for vertical Shorts. A
// height filter would give Shorts a 144x256 stream, so the limit is applied
// with yt-dlp's "res" sort field, which is the smaller dimension. H.264/AAC in
// MP4 is preferred so the result plays in WhatsApp without re-encoding.
func selection(quality string) []string {
	resolution := cmp.Or(strings.TrimSuffix(quality, "p"), "360")
	format := "bv*+ba/b"
	if resolution == "360" {
		format = "18/" + format // A ready-made 360p MP4.
	}
	return []string{"-f", format, "-S", "res:" + resolution + ",vcodec:h264,ext:mp4:m4a"}
}

// DownloadAudio returns the path of a new MP3 file that the caller removes.
func (s *Service) DownloadAudio(ctx context.Context, url string, options Download) (string, error) {
	return s.download(ctx, url, options, recipe{
		format: "audio", extension: ".mp3", selection: []string{"-f", "bestaudio/best"},
		processing: []string{
			"--extract-audio", "--audio-format", "mp3",
			// yt-dlp maps music fields (track, artist, album, track/disc,
			// composer and genre) to ID3; unavailable fields stay unset.
			"--embed-metadata", "--parse-metadata", "%(release_date,release_year,upload_date|).4s:%(meta_date)s",
			"--embed-thumbnail", "--convert-thumbnails", "jpg",
		},
		finish: func(file string, maxBytes int64) error { return s.lyrics.enrich(ctx, file, url, maxBytes) },
	})
}

func (s *Service) download(ctx context.Context, url string, options Download, how recipe) (string, error) {
	address, err := netguard.ParseURL(url) // As in Info.
	if err != nil {
		return "", err
	}
	// yt-dlp reports an absolute path only when it was given one.
	directory, err := filepath.Abs(cmp.Or(options.Directory, s.settings.TmpDir))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return "", err
	}
	base, maxBytes := filepath.Join(directory, newID()), cmp.Or(options.MaxBytes, maxFileBytes)
	file := base + how.extension
	output, err := s.run(ctx, slices.Concat(how.selection, []string{"-o", base + ".%(ext)s"}, how.processing, []string{
		"--no-playlist", "--playlist-end", "1", "--print", "after_move:filepath",
		"--max-filesize", strconv.FormatInt(maxBytes, 10), "--", address.String(),
	})...)
	if err == nil {
		err = check(file, output, maxBytes)
	}
	if err == nil {
		err = how.finish(file, maxBytes)
	}
	if err == nil {
		s.stalls.succeeded()
		return file, nil
	}
	discard(file)
	if own, ok := errors.AsType[*apperr.Error](err); ok {
		return "", own
	}
	reason, details := diagnose(ctx, err)
	slog.Error("YTDL download failed", append(details, "reason", reason, "format", how.format)...)
	s.stalls.failed(reason)
	return "", apperr.New(500, "Failed to download media.")
}

// newID is a random UUID. The job service knows by this form which partial
// files an earlier process left behind.
func newID() string {
	var id [16]byte
	_, _ = rand.Read(id[:]) // Never fails; it would crash the program.
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

// check makes sure that yt-dlp made file and that its size is acceptable.
func check(file string, output proc.Output, maxBytes int64) error {
	lines := bytes.Split(bytes.TrimSpace(output.Stdout), []byte("\n"))
	reported := string(bytes.TrimSpace(lines[len(lines)-1]))
	info, err := os.Stat(file)
	if err != nil || !samePath(reported, file) {
		return examine(file, reported, output)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBytes {
		return apperr.New(413, "Downloaded media is empty or exceeds the size limit.")
	}
	return nil
}

func samePath(reported, file string) bool {
	path, err := filepath.Abs(reported)
	return err == nil && path == file
}

// leftovers lists everything a download made: file and its names with other
// extensions.
func leftovers(file string) ([]string, error) {
	prefix := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file)) + "."
	entries, err := os.ReadDir(filepath.Dir(file))
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			names = append(names, entry.Name())
		}
	}
	return names, err
}

func discard(file string) {
	names, err := leftovers(file)
	for _, name := range names {
		err = errors.Join(err, os.Remove(filepath.Join(filepath.Dir(file), name)))
	}
	if err != nil {
		slog.Warn("Failed to clean up partial download")
	}
}
