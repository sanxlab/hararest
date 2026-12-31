// Package proc runs the command-line programs this server depends on.
package proc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// Variables that yt-dlp, FFmpeg, Tesseract and the Python scrapers may need:
// finding programs, caches, certificates, language data and a local proxy.
// Everything else stays here, so a new secret is safe without being listed.
var passedOn = []string{
	"PATH", "HOME", "TMPDIR", "TZ", "LANG", "LC_ALL", "LC_CTYPE",
	"XDG_CACHE_HOME", "XDG_CONFIG_HOME",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "TESSDATA_PREFIX",
	"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
	"http_proxy", "https_proxy", "all_proxy", "no_proxy",
}

func environment(extra []string) []string {
	var variables []string
	for _, name := range passedOn {
		if value, ok := os.LookupEnv(name); ok {
			variables = append(variables, name+"="+value)
		}
	}
	return append(variables, extra...)
}

// ErrTooMuchOutput means a program printed more than MaxOutput bytes.
var ErrTooMuchOutput = errors.New("the program printed too much")

type Command struct {
	Path      string
	Args      []string
	Stdin     []byte
	Env       []string // Added to the few variables every program gets.
	Timeout   time.Duration
	MaxOutput int // For standard output and standard error each.
}

type Output struct{ Stdout, Stderr []byte }

// Error is a program that did not finish well, with what it printed so far.
type Error struct {
	Output
	Err      error
	ExitCode int // -1 when it did not exit by itself.
	TimedOut bool
	Missing  bool // The program does not exist.
}

func (e *Error) Error() string { return fmt.Sprintf("program failed: %v", e.Err) }
func (e *Error) Unwrap() error { return e.Err }

// Run starts a program and waits for it. When ctx ends, the time is up or it
// prints too much, the program and everything it started are killed.
func Run(ctx context.Context, command Command) (Output, error) {
	timed, cancel := context.WithTimeout(ctx, command.Timeout)
	defer cancel()
	timed, stop := context.WithCancelCause(timed)
	defer stop(nil)

	process := exec.CommandContext(timed, command.Path, command.Args...)
	process.Env = environment(command.Env)
	process.Stdin = bytes.NewReader(command.Stdin)
	full := func() { stop(ErrTooMuchOutput) }
	stdout, stderr := capture{limit: command.MaxOutput, full: full}, capture{limit: command.MaxOutput, full: full}
	process.Stdout, process.Stderr = &stdout, &stderr
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	process.Cancel = func() error { return syscall.Kill(-process.Process.Pid, syscall.SIGKILL) }
	process.WaitDelay = 5 * time.Second // For output pipes held by a stray child.

	err := process.Run()
	output := Output{stdout.kept.Bytes(), stderr.kept.Bytes()}
	// A program can finish well before it is stopped, but its output is cut off.
	if err == nil && !errors.Is(context.Cause(timed), ErrTooMuchOutput) {
		return output, nil
	}
	failure := &Error{Output: output, Err: err, ExitCode: -1, Missing: errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound)}
	if cause := context.Cause(timed); cause != nil {
		failure.Err = cause
		failure.TimedOut = ctx.Err() == nil && errors.Is(cause, context.DeadlineExceeded)
	} else if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		failure.ExitCode = exit.ExitCode()
	}
	return output, failure
}

// capture keeps at most limit bytes. The buffer is not embedded: its ReadFrom
// would let output in without counting it.
type capture struct {
	kept  bytes.Buffer
	limit int
	full  func()
}

func (c *capture) Write(part []byte) (int, error) {
	if room := c.limit - c.kept.Len(); len(part) > room {
		c.kept.Write(part[:max(room, 0)])
		c.full()
		return len(part), nil
	}
	return c.kept.Write(part)
}
