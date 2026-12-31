package youtube

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

const saveBoth = `case " $* " in *" --extract-audio "*) type=mp3;; *) type=mp4;; esac
printf 'media %s' $type > "$(file $type)"; echo; file $type`

func TestDownloads(t *testing.T) {
	network := []string{"--js-runtimes", "node", "--socket-timeout", "15", "--retries", "2", "--fragment-retries", "2",
		"--use-extractors", "youtube.*"}
	limits := []string{"--no-playlist", "--playlist-end", "1", "--print", "after_move:filepath", "--max-filesize", "268435456", "--", videoPage}
	movie := []string{"--merge-output-format", "mp4", "--recode-video", "mp4", "--postprocessor-args",
		"ffmpeg:-c:v libx264 -profile:v main -level 3.1 -preset veryfast -crf 23 -pix_fmt yuv420p -c:a aac -b:a 128k -movflags +faststart"}
	for _, tt := range []struct {
		path, quality, kind, extension string
		arguments                      []string // Around the output file, which is "-o <file>".
	}{
		{"/video", "", "video/mp4", "mp4", slices.Concat([]string{"-f", "18/bv*+ba/b", "-S", "res:360,vcodec:h264,ext:mp4:m4a", "-o", ""}, movie)},
		{"/video", "360p", "video/mp4", "mp4", slices.Concat([]string{"-f", "18/bv*+ba/b", "-S", "res:360,vcodec:h264,ext:mp4:m4a", "-o", ""}, movie)},
		{"/video", "720p", "video/mp4", "mp4", slices.Concat([]string{"-f", "bv*+ba/b", "-S", "res:720,vcodec:h264,ext:mp4:m4a", "-o", ""}, movie)},
		{"/video", "1080", "video/mp4", "mp4", slices.Concat([]string{"-f", "bv*+ba/b", "-S", "res:1080,vcodec:h264,ext:mp4:m4a", "-o", ""}, movie)},
		{"/audio", "", "audio/mpeg", "mp3", []string{"-f", "bestaudio/best", "-o", "", "--extract-audio", "--audio-format", "mp3", "--embed-metadata",
			"--parse-metadata", "%(release_date,release_year,upload_date|).4s:%(meta_date)s", "--embed-thumbnail", "--convert-thumbnails", "jpg"}},
	} {
		s := setup(t, saveBoth)
		// Older clients send an empty quality for both kinds.
		answer := get(t, s, tt.path, "url", video, "quality", tt.quality)
		header := answer.Header()
		name := regexp.MustCompile(`^attachment; filename="([0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12})\.` + tt.extension + `"$`).
			FindStringSubmatch(header.Get("Content-Disposition"))
		if answer.Code != 200 || answer.Body.String() != "media "+tt.extension || header.Get("Content-Type") != tt.kind ||
			header.Get("Content-Length") != "9" || header.Get("Cache-Control") != "public, max-age=0" || header.Get("Accept-Ranges") != "bytes" || name == nil {
			t.Fatalf("%s %s gave %d %s %v", tt.path, tt.quality, answer.Code, answer.Body, header)
		}
		tt.arguments[slices.Index(tt.arguments, "-o")+1] = filepath.Join(s.settings.TmpDir, name[1]+".%(ext)s")
		if got, want := calls(t, s.settings.Path), slices.Concat(network, tt.arguments, limits); len(got) != 1 || !slices.Equal(got[0], want) {
			t.Errorf("%s %s: yt-dlp got\n%q, want\n%q", tt.path, tt.quality, got, want)
		}
		if left := files(t, s); len(left) > 0 {
			t.Errorf("%s left %q", tt.path, left)
		}
	}
}

// yt-dlp prints a path relative to its own directory when it gets a relative one.
func TestRelativeDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	s := setup(t, saveBoth, func(o *Options) { o.Settings.TmpDir = "./tmp" })
	file, err := s.DownloadAudio(t.Context(), video, Download{Directory: "tmp/jobs"})
	if err != nil || !filepath.IsAbs(file) || !strings.HasSuffix(filepath.Dir(file), "/tmp/jobs") || !exists(file) {
		t.Errorf("DownloadAudio() = %q, %v", file, err)
	}
}

func TestSimultaneousDownloadsStayApart(t *testing.T) {
	s := setup(t, saveBoth)
	var lock sync.Mutex
	seen := map[string]bool{}
	var working sync.WaitGroup
	for range 2 {
		working.Go(func() {
			file, err := s.DownloadVideo(t.Context(), video, "", Download{})
			lock.Lock()
			defer lock.Unlock()
			if err != nil || !exists(file) || seen[file] {
				t.Errorf("DownloadVideo() = %q, %v", file, err)
			}
			seen[file] = true
		})
	}
	working.Wait()
}

func TestRemovesPartialFiles(t *testing.T) {
	s := setup(t, `echo part > "$(file mp4.part)"; echo other > "$(file webm)"; exit 1`)
	if err := os.WriteFile(filepath.Join(s.settings.TmpDir, "unrelated.mp4"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	expect(t, get(t, s, "/video", "url", video), 500, hidden)
	if left := files(t, s); !slices.Equal(left, []string{"unrelated.mp4"}) {
		t.Errorf("left %q, want only the unrelated file", left)
	}
}

func TestLimitsTheSizeOfAFile(t *testing.T) {
	s := setup(t, saveBoth)
	_, err := s.DownloadAudio(t.Context(), video, Download{MaxBytes: 4})
	if apperr.Status(err) != 413 || err.Error() != "Downloaded media is empty or exceeds the size limit." {
		t.Errorf("DownloadAudio() = %v, want 413", err)
	}
	if got := calls(t, s.settings.Path)[0]; !slices.Contains(got, "4") {
		t.Errorf("yt-dlp got %q, want the limit of 4 bytes", got)
	}
	empty := setup(t, `: > "$(file mp4)"; file mp4`)
	expect(t, get(t, empty, "/video", "url", video), 413, `{"status":"fail","message":"Downloaded media is empty or exceeds the size limit."}`)
	if left := append(files(t, s), files(t, empty)...); len(left) > 0 {
		t.Errorf("left %q", left)
	}
}

func TestLogsWhyADownloadFailed(t *testing.T) {
	const secrets = " --cookies /private/cookies.txt https://example.com?token=secret"
	for _, tt := range []struct {
		script  string
		details map[string]any
	}{
		{"echo 'ERROR: HTTP Error 403: Forbidden" + secrets + "' >&2; exit 1", map[string]any{"reason": "upstream_http_error", "upstreamStatus": 403.0, "exitCode": 1.0}},
		{"echo 'ERROR: http status code: 429" + secrets + "' >&2; exit 1", map[string]any{"reason": "upstream_http_error", "upstreamStatus": 429.0, "exitCode": 1.0}},
		{`echo "ERROR: Sign in to confirm you're not a bot` + secrets + `" >&2; exit 1`, map[string]any{"reason": "youtube_verification_required", "exitCode": 1.0}},
		{"echo 'ERROR: YoutubeCoverSource postprocessor could not be loaded' >&2; exit 1", map[string]any{"reason": "cover_plugin_failed", "exitCode": 1.0}},
		{"echo 'ERROR: Requested format is not available' >&2; exit 1", map[string]any{"reason": "format_unavailable", "exitCode": 1.0}},
		{"echo 'ERROR: Failed to download thumbnail' >&2; exit 1", map[string]any{"reason": "cover_failed", "exitCode": 1.0}},
		{"echo 'ERROR: ffmpeg exited with code 1' >&2; exit 1", map[string]any{"reason": "postprocessing_failed", "exitCode": 1.0}},
		{"echo 'ERROR: Connection timed out' >&2; exit 1", map[string]any{"reason": "network_timeout", "exitCode": 1.0}},
		{"echo 'ERROR: [download] Got error: 5000 bytes read, 95000 more expected. Giving up after 2 retries' >&2; exit 1", map[string]any{"reason": "connection_lost", "exitCode": 1.0}},
		{`echo "ERROR: ('Connection aborted.', RemoteDisconnected('Remote end closed connection without response'))" >&2; exit 1`, map[string]any{"reason": "connection_lost", "exitCode": 1.0}},
		{"echo 'ERROR: [Errno 104] Connection reset by peer' >&2; exit 1", map[string]any{"reason": "connection_lost", "exitCode": 1.0}},
		{"echo 'ERROR: Did not get any data blocks' >&2; exit 1", map[string]any{"reason": "connection_lost", "exitCode": 1.0}},
		{"echo 'ERROR: [SSL: UNEXPECTED_EOF_WHILE_READING] EOF occurred in violation of protocol' >&2; exit 1", map[string]any{"reason": "connection_lost", "exitCode": 1.0}},
		{"echo 'ERROR: Failed to establish a new connection: [Errno 111] Connection refused' >&2; exit 1", map[string]any{"reason": "connection_failed", "exitCode": 1.0}},
		{"echo 'ERROR: Failed to resolve rr1.googlevideo.com' >&2; exit 1", map[string]any{"reason": "connection_failed", "exitCode": 1.0}},
		{`echo "ERROR: Video unavailable. This content isn't available, try again later. The current session has been rate-limited" >&2; exit 1`, map[string]any{"reason": "rate_limited", "exitCode": 1.0}},
		{"echo 'ERROR: [youtube] Private video' >&2; exit 1", map[string]any{"reason": "video_unavailable", "exitCode": 1.0}},
		{"echo 'ERROR: [youtube] This video is not available' >&2; exit 1", map[string]any{"reason": "video_unavailable", "exitCode": 1.0}},
		{"echo '" + secrets + "' >&2; exit 2", map[string]any{"reason": "extractor_failed", "exitCode": 2.0}},
		{"kill -9 $$", map[string]any{"reason": "process_killed"}},
	} {
		log := record(t)
		s := setup(t, tt.script)
		if _, err := s.DownloadAudio(t.Context(), video, Download{}); apperr.Status(err) != 500 || err.Error() != "Failed to download media." {
			t.Errorf("%s: DownloadAudio() = %v", tt.script, err)
		}
		tt.details["format"] = "audio"
		log.expect(t, "YTDL download failed", tt.details)
		log.refuse(t, "private", "secret", "cookies", "example.com", "youtu.be")
	}

	log := record(t)
	s := setup(t, "")
	s.settings.Path = "/does/not/exist/yt-dlp"
	expect(t, get(t, s, "/video", "url", video), 500, hidden)
	log.expect(t, "YTDL download failed", map[string]any{"format": "video", "reason": "binary_missing"})
}

// yt-dlp can end well without the file we asked for, for example when it is
// over the size limit. The log must tell these cases apart.
func TestLogsWhatIsMissing(t *testing.T) {
	const warning = "WARNING: File is larger than max-filesize; skipping\nAuthorization: Bearer private-secret\nCookie: session=private-secret\nhttps://example.com/video?token=private-secret\n"
	for _, tt := range []struct {
		name, script string
		details      map[string]any
	}{
		{"empty output", `echo part > "$(file mp4.part)"; echo part > "$(file f137.mp4.part-Frag3)"; echo other > "$(file webm)"; cat >&2 <<'END'` + "\n" + warning + "END\n", map[string]any{
			"outputState": "empty_stdout", "expectedFileExists": false, "reportedPathMatches": false, "reportedExtension": "unknown",
			"partialFiles": 2.0, "otherOutputFiles": 1.0, "stdoutBytes": 0.0, "stderrBytes": float64(len(warning)),
			"stdoutLines": 0.0, "stderrLines": 4.0, "stdoutSummary": "none", "stderrSummary": "size_limit,skipped,warning",
		}},
		{"another path", `echo done > "$(file mp4)"; echo /private/token=private-secret.webm; echo ERROR: HTTP Error 429 timed out >&2`, map[string]any{
			"outputState": "path_mismatch", "expectedFileExists": true, "reportedPathMatches": false, "reportedExtension": ".webm",
			"partialFiles": 0.0, "otherOutputFiles": 0.0, "stdoutBytes": 35.0, "stderrBytes": 32.0,
			"stdoutLines": 1.0, "stderrLines": 1.0, "stdoutSummary": "none", "stderrSummary": "http_429,timeout,error",
		}},
		{"no file", `file mp4`, map[string]any{
			"outputState": "file_missing", "expectedFileExists": false, "reportedPathMatches": true, "reportedExtension": ".mp4",
			"partialFiles": 0.0, "otherOutputFiles": 0.0, "stderrBytes": 0.0, "stdoutLines": 1.0, "stderrLines": 0.0, "stdoutSummary": "none", "stderrSummary": "none",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			log := record(t)
			s := setup(t, tt.script)
			expect(t, get(t, s, "/video", "url", video), 500, hidden)
			if tt.name == "no file" {
				tt.details["stdoutBytes"] = float64(len(s.settings.TmpDir) + len("/") + 36 + len(".mp4\n"))
			}
			tt.details["format"], tt.details["reason"], tt.details["directoryReadable"] = "video", "output_missing", true
			log.expect(t, "YTDL download failed", tt.details)
			log.refuse(t, "private", "secret", "Authorization", "example.com", s.settings.TmpDir)
			if left := files(t, s); len(left) > 0 {
				t.Errorf("left %q", left)
			}
		})
	}
}

func TestStalledDownloadsAskForARestart(t *testing.T) {
	restarts := 0
	s := setup(t, `echo "ERROR: $(cat "$0.problem")" >&2; exit 1`, func(o *Options) {
		o.Settings.StallRestartAfter, o.Restart = 2, func() { restarts++ }
	})
	s.stalls.started = s.stalls.started.Add(-11 * 60e9)
	attempt := func(link, problem string) {
		t.Helper()
		if err := os.WriteFile(s.settings.Path+".problem", []byte(problem), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _ = s.DownloadVideo(t.Context(), link, "", Download{})
	}
	attempt(video, "Connection timed out")
	attempt("https://youtu.be/BaW_jenozKc", "Private video") // Says nothing about the connection.
	attempt(videoPage, "Connection timed out")               // The first video again.
	if restarts != 0 {
		t.Fatal("asked for a restart although only one video stalled")
	}
	attempt("https://youtu.be/BaW_jenozKc", "[download] Got error: 5000 bytes read, 95000 more expected. Giving up after 2 retries")
	if restarts != 1 {
		t.Errorf("asked for %d restarts after two videos stalled, want 1", restarts)
	}
}
