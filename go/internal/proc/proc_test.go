package proc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func shell(script string) Command {
	return Command{Path: "/bin/sh", Args: []string{"-c", script}, Timeout: 10 * time.Second, MaxOutput: 1 << 20}
}

func TestRunCollectsOutput(t *testing.T) {
	command := shell(`cat; echo problem >&2`)
	command.Stdin = []byte("input")
	output, err := Run(t.Context(), command)
	if err != nil || string(output.Stdout) != "input" || string(output.Stderr) != "problem\n" {
		t.Errorf("Run() = %q %q %v", output.Stdout, output.Stderr, err)
	}
}

// Programs that parse untrusted pages and files must not see our secrets.
func TestRunHidesSecrets(t *testing.T) {
	for _, name := range []string{"API_KEYS", "HOME_HELPER_TOKEN", "CAI_TOKEN", "TAILSCALE_AUTHKEY", "SOME_FUTURE_TOKEN"} {
		t.Setenv(name, "secret-"+name)
	}
	t.Setenv("XDG_CACHE_HOME", "/tmp/cache")
	command := shell(`env | grep -c secret-; echo "$XDG_CACHE_HOME $OMP_THREAD_LIMIT"`)
	command.Env = []string{"OMP_THREAD_LIMIT=1"}
	output, err := Run(t.Context(), command)
	if err != nil || string(output.Stdout) != "0\n/tmp/cache 1\n" {
		t.Errorf("Run() = %q, %v", output.Stdout, err)
	}
}

func TestRunReportsFailures(t *testing.T) {
	failure := func(command Command) *Error {
		t.Helper()
		_, err := Run(t.Context(), command)
		failure, ok := errors.AsType[*Error](err)
		if !ok {
			t.Fatalf("Run() = %v, want *Error", err)
		}
		return failure
	}
	if got := failure(shell(`echo partial; echo reason >&2; exit 3`)); got.ExitCode != 3 || got.TimedOut ||
		string(got.Stdout) != "partial\n" || string(got.Stderr) != "reason\n" {
		t.Errorf("exit 3 gave %+v", got)
	}
	if got := failure(Command{Path: "/does/not/exist", Timeout: time.Second, MaxOutput: 10}); !got.Missing || got.ExitCode != -1 {
		t.Errorf("a missing program gave %+v", got)
	}
	slow := shell(`echo partial; sleep 30`)
	slow.Timeout = 200 * time.Millisecond
	started := time.Now()
	if got := failure(slow); !got.TimedOut || string(got.Stdout) != "partial\n" || time.Since(started) > 5*time.Second {
		t.Errorf("a slow program gave %+v after %v", got, time.Since(started))
	}
	loud := shell(`head -c 5000 /dev/zero; sleep 30`)
	loud.MaxOutput = 1000
	if got := failure(loud); !errors.Is(got, ErrTooMuchOutput) {
		t.Errorf("a loud program gave %+v", got)
	}
	// Here the shell is gone when the output comes, so nothing is left to stop.
	finished := shell(`(sleep 0.1; head -c 5000 /dev/zero) &`)
	finished.MaxOutput = 1000
	if got := failure(finished); !errors.Is(got, ErrTooMuchOutput) || len(got.Stdout) != 1000 {
		t.Errorf("a loud program that had finished gave %+v", got)
	}
}

// yt-dlp starts FFmpeg; stopping only yt-dlp would leave FFmpeg running.
func TestCancelStopsChildrenToo(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for range 200 {
			if content, _ := os.ReadFile(pidFile); strings.HasSuffix(string(content), "\n") {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	_, err := Run(ctx, shell(`sleep 30 & echo $! > `+pidFile+`; wait`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() = %v, want a cancellation", err)
	}
	content, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	child := "/proc/" + strings.TrimSpace(string(content)) + "/stat"
	for range 100 {
		state, err := os.ReadFile(child)
		if err != nil || strings.Contains(string(state), ") Z ") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("the child process still runs")
}
