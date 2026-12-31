package youtube

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/proc"
)

const (
	needsVerification = "youtube_verification_required"
	stalled           = "network_timeout"
	lost              = "connection_lost"
	unreachable       = "connection_failed"
)

// symptom is a fixed label for something yt-dlp printed. The log gets only
// such labels: raw output can contain credentials, cookie data, signed URLs,
// user-controlled titles and local paths.
type symptom struct {
	label   string
	pattern *regexp.Regexp
}

var (
	saysForbidden = regexp.MustCompile(`\b403\b`)
	httpStatus    = regexp.MustCompile(`(?i)HTTP(?: Error| status(?: code)?)?[: ]+(\d{3})\b`)
	partialFile   = regexp.MustCompile(`\.(part|ytdl)(?:$|\.)|\.part-Frag\d+$`)

	// Reasons for a failure, most telling first.
	reasons = []symptom{
		{"cover_plugin_failed", regexp.MustCompile(`(?i)YoutubeCoverSource|yt_dlp_plugins|no such postprocessor`)},
		{needsVerification, regexp.MustCompile(`(?i)sign in|confirm you.re not a bot|login required|cookies.*(?:expired|invalid)`)},
		{"upstream_http_error", httpStatus},
		{stalled, regexp.MustCompile(`(?i)timed? out|timeout|ETIMEDOUT`)},
		{lost, regexp.MustCompile(`(?i)more expected|connection (?:aborted|broken|reset)|did not get any data blocks|unexpected_eof|eof occurred`)},
		{unreachable, regexp.MustCompile(`(?i)connection refused|failed to resolve|network is unreachable|no route to host`)},
		{"rate_limited", regexp.MustCompile(`(?i)rate-limited|try again later`)},
		{"video_unavailable", regexp.MustCompile(`(?i)private video|video (?:is )?(?:not available|unavailable)|has been removed|members-only`)},
		{"format_unavailable", regexp.MustCompile(`(?i)requested format.*not available|no video formats`)},
		{"cover_failed", regexp.MustCompile(`(?i)thumbnail|image data|invalid image`)},
		{"postprocessing_failed", regexp.MustCompile(`(?i)ffmpeg|ffprobe|postprocessing`)},
	}

	// Hints in the output of a run that made no file.
	hints = []symptom{
		{"size_limit", regexp.MustCompile(`(?i)max.filesize|larger than|smaller than|file.*size.*limit`)},
		{"skipped", regexp.MustCompile(`(?i)skipping|skipped|does not pass filter`)},
		{"verification", regexp.MustCompile(`(?i)sign in|not a bot|login required`)},
		{"http_403", regexp.MustCompile(`(?i)HTTP(?: Error)?[: ]+403\b`)},
		{"http_429", regexp.MustCompile(`(?i)HTTP(?: Error)?[: ]+429\b`)},
		{"timeout", regexp.MustCompile(`(?i)timed? out|timeout`)},
		{"postprocessing", regexp.MustCompile(`(?i)ffmpeg|ffprobe|postprocess|merger|remux`)},
		{"warning", regexp.MustCompile(`(?i)warning`)},
		{"error", regexp.MustCompile(`(?i)error`)},
	}
)

// diagnose says why yt-dlp failed, with more details for the log.
func diagnose(ctx context.Context, err error) (reason string, details []any) {
	if missing, ok := errors.AsType[*missingOutput](err); ok {
		return "output_missing", missing.details
	}
	failure, ok := errors.AsType[*proc.Error](err)
	exit, exited := errors.AsType[*exec.ExitError](err)
	switch {
	case ctx.Err() != nil:
		return "cancelled", nil
	case !ok: // JSON that cannot be read.
		return "extractor_failed", nil
	case failure.Missing:
		return "binary_missing", nil
	case failure.TimedOut || exited && !exit.Exited():
		return "process_killed", nil
	}
	reason = "extractor_failed"
	if i := slices.IndexFunc(reasons, func(s symptom) bool { return s.pattern.Match(failure.Stderr) }); i >= 0 {
		reason = reasons[i].label
	}
	if status := httpStatus.FindSubmatch(failure.Stderr); status != nil {
		code, _ := strconv.Atoi(string(status[1]))
		details = append(details, "upstreamStatus", code)
	}
	if exited {
		details = append(details, "exitCode", exit.ExitCode())
	}
	return reason, details
}

// conceal logs why yt-dlp failed and returns an error that says only message.
// Errors meant for clients stay as they are.
func conceal(ctx context.Context, event string, err error, message string) error {
	if own, ok := errors.AsType[*apperr.Error](err); ok {
		return own
	}
	reason, details := diagnose(ctx, err)
	slog.Error(event, append(details, "reason", reason)...)
	return apperr.New(500, message)
}

// missingOutput means that yt-dlp ended well without the file we asked for,
// for example because the file is over the size limit.
type missingOutput struct{ details []any }

func (*missingOutput) Error() string { return "yt-dlp did not make the file" }

// examine describes a run that did not make file. It must run before the
// leftovers are removed.
func examine(file, reported string, output proc.Output) *missingOutput {
	_, missing := os.Stat(file)
	matches := samePath(reported, file)
	state := "file_missing"
	if reported == "" {
		state = "empty_stdout"
	} else if !matches {
		state = "path_mismatch"
	}
	extension := strings.ToLower(filepath.Ext(reported))
	if !slices.Contains([]string{".mp4", ".mp3", ".webm", ".mkv", ".m4a", ".part", ".ytdl"}, extension) {
		extension = "unknown"
	}
	names, unreadable := leftovers(file)
	partial, other := 0, 0
	for _, name := range names {
		if partialFile.MatchString(name) {
			partial++
		} else if name != filepath.Base(file) {
			other++
		}
	}
	return &missingOutput{[]any{
		"outputState", state, "expectedFileExists", missing == nil, "reportedPathMatches", matches, "reportedExtension", extension,
		"directoryReadable", unreadable == nil, "partialFiles", partial, "otherOutputFiles", other,
		"stdoutBytes", len(output.Stdout), "stderrBytes", len(output.Stderr),
		"stdoutLines", countLines(output.Stdout), "stderrLines", countLines(output.Stderr),
		"stdoutSummary", summarize(output.Stdout), "stderrSummary", summarize(output.Stderr),
	}}
}

func countLines(output []byte) int {
	count := 0
	for line := range bytes.Lines(output) {
		if len(bytes.TrimSpace(line)) > 0 {
			count++
		}
	}
	return count
}

func summarize(output []byte) string {
	var found []string
	for _, hint := range hints {
		if hint.pattern.Match(output) {
			found = append(found, hint.label)
		}
	}
	if found == nil {
		return "none"
	}
	return strings.Join(found, ",")
}
