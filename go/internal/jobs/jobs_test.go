package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// value is work that is done at once.
func value(data any) Work {
	return func(context.Context) (Result, error) { return Data{data}, nil }
}

// gated is work that waits for the gate to close.
func gated(gate <-chan struct{}) Work {
	return func(context.Context) (Result, error) { <-gate; return Data{"done"}, nil }
}

// service runs a test on a fake clock; every wait ends as soon as nothing
// else can happen.
func service(t *testing.T, change func(*Limits), test func(*testing.T, *Service)) {
	synctest.Test(t, func(t *testing.T) {
		limits := DefaultLimits
		if change != nil {
			change(&limits)
		}
		jobs := New(limits, "")
		defer jobs.Close()
		test(t, jobs)
	})
}

func submit(t *testing.T, jobs *Service, name string, work Work, options ...Option) Snapshot {
	t.Helper()
	job, err := jobs.Submit(name, work, options...)
	if err != nil {
		t.Fatalf("Submit(%s): %v", name, err)
	}
	return job
}

func expectState(t *testing.T, jobs *Service, id string, want State) Snapshot {
	t.Helper()
	job, err := jobs.Get(id)
	if err != nil || job.State != want {
		t.Fatalf("job is %q (%s, %v), want %q", job.State, job.Error, err, want)
	}
	return job
}

func TestCapacityAndIdempotency(t *testing.T) {
	service(t, func(l *Limits) { l.Concurrency, l.MaxJobs = 1, 2 }, func(t *testing.T, jobs *Service) {
		gate := make(chan struct{})
		started := []string{}
		work := func(name string) Work {
			return func(context.Context) (Result, error) {
				started = append(started, name)
				<-gate
				return nil, errors.New("private cookie path should never reach client")
			}
		}
		one := submit(t, jobs, "one", work("one"), WithKey("same-key-12345678"))
		if one.State != Queued {
			t.Errorf("a new job is %q, want queued", one.State)
		}
		if again := submit(t, jobs, "one", work("again"), WithKey("same-key-12345678")); again.ID != one.ID {
			t.Error("a repeated key must return the same job")
		}
		if _, err := jobs.Submit("different", work("different"), WithKey("same-key-12345678")); apperr.Status(err) != 409 {
			t.Errorf("a key used for something else gave %v", err)
		}
		if _, err := jobs.Submit("one", work("bad key"), WithKey("short")); apperr.Status(err) != 400 {
			t.Errorf("a short key gave %v", err)
		}
		submit(t, jobs, "two", work("two"))
		if _, err := jobs.Submit("three", work("three")); apperr.Status(err) != 503 || err.Error() != "Antrean job penuh. Coba lagi nanti." {
			t.Errorf("a full queue gave %v", err)
		}
		synctest.Wait()
		if !slices.Equal(started, []string{"one"}) {
			t.Fatalf("started %v, want only the first", started)
		}
		close(gate)
		synctest.Wait()
		if failed := expectState(t, jobs, one.ID, Failed); failed.Error != "Gagal menyiapkan media. Coba lagi nanti." {
			t.Errorf("error = %q", failed.Error)
		}
		if !slices.Equal(started, []string{"one", "two"}) {
			t.Errorf("started %v, want both", started)
		}
	})
}

func TestFinishedJobsStayReadableButDoNotCount(t *testing.T) {
	service(t, func(l *Limits) { l.Concurrency, l.MaxJobs = 1, 2 }, func(t *testing.T, jobs *Service) {
		one, two := submit(t, jobs, "one", value(1)), submit(t, jobs, "two", value(2))
		synctest.Wait()
		expectState(t, jobs, two.ID, Ready)
		three := submit(t, jobs, "three", value(3))
		synctest.Wait()
		expectState(t, jobs, three.ID, Ready)
		if got, _ := json.Marshal(expectState(t, jobs, one.ID, Ready).Result); string(got) != `{"kind":"data","data":1}` {
			t.Errorf("result = %s", got)
		}
	})
}

func TestEvictsTheOldestFinishedJob(t *testing.T) {
	service(t, func(l *Limits) { l.MaxRetained = 2 }, func(t *testing.T, jobs *Service) {
		one := submit(t, jobs, "one", value(1))
		synctest.Wait()
		two := submit(t, jobs, "two", value(2))
		synctest.Wait()
		submit(t, jobs, "three", value(3))
		if _, err := jobs.Get(one.ID); apperr.Status(err) != 410 {
			t.Errorf("the oldest job gave %v, want 410", err)
		}
		expectState(t, jobs, two.ID, Ready)
	})
}

func TestStaysFullWhenEveryJobIsActive(t *testing.T) {
	service(t, func(l *Limits) { l.Concurrency, l.MaxJobs, l.MaxRetained = 1, 4, 2 }, func(t *testing.T, jobs *Service) {
		gate := make(chan struct{})
		defer close(gate)
		submit(t, jobs, "one", gated(gate))
		submit(t, jobs, "two", gated(gate))
		if _, err := jobs.Submit("three", value(3)); apperr.Status(err) != 503 {
			t.Errorf("Submit() = %v, want 503", err)
		}
	})
}

func TestLanes(t *testing.T) {
	limits := func(l *Limits) {
		l.Concurrency, l.LensConcurrency, l.LensMaxJobs, l.CAIConcurrency, l.CAIMaxJobs = 1, 1, 2, 2, 3
	}
	service(t, limits, func(t *testing.T, jobs *Service) {
		gate := make(chan struct{})
		lens := []Snapshot{submit(t, jobs, "lens-1", gated(gate), InLane(Lens)), submit(t, jobs, "lens-2", gated(gate), InLane(Lens))}
		if _, err := jobs.Submit("lens-3", gated(gate), InLane(Lens)); apperr.Status(err) != 503 || err.Error() != "Antrean Google Lens penuh. Coba lagi nanti." {
			t.Errorf("a third Lens job gave %v", err)
		}
		chats := []Snapshot{}
		for _, name := range []string{"cai-1", "cai-2", "cai-3"} {
			chats = append(chats, submit(t, jobs, name, gated(gate), InLane(CAI)))
		}
		if _, err := jobs.Submit("cai-4", gated(gate), InLane(CAI)); apperr.Status(err) != 503 || err.Error() != "Antrean c.ai penuh. Coba lagi nanti." {
			t.Errorf("a fourth chat gave %v", err)
		}
		media := submit(t, jobs, "media", value("media"))
		synctest.Wait()

		expectState(t, jobs, media.ID, Ready)
		expectState(t, jobs, lens[1].ID, Queued)
		if first := expectState(t, jobs, lens[0].ID, Processing); first.PollAfterMs != 3000 {
			t.Errorf("a Lens job says to poll after %d ms", first.PollAfterMs)
		}
		if first := expectState(t, jobs, chats[0].ID, Processing); first.PollAfterMs != 1500 {
			t.Errorf("a chat says to poll after %d ms", first.PollAfterMs)
		}
		expectState(t, jobs, chats[1].ID, Processing)
		if waiting := expectState(t, jobs, chats[2].ID, Queued); waiting.PollAfterMs != 5000 {
			t.Errorf("a waiting chat says to poll after %d ms", waiting.PollAfterMs)
		}
		close(gate)
		synctest.Wait()
		for _, job := range append(lens, chats...) {
			expectState(t, jobs, job.ID, Ready)
		}
	})
}

func TestChatsDoNotUseTheSharedCapacity(t *testing.T) {
	service(t, func(l *Limits) { l.MaxJobs = 1 }, func(t *testing.T, jobs *Service) {
		gate := make(chan struct{})
		defer close(gate)
		for _, name := range []string{"cai-1", "cai-2", "cai-3"} {
			submit(t, jobs, name, gated(gate), InLane(CAI))
		}
		media := submit(t, jobs, "media", value("media"))
		synctest.Wait()
		expectState(t, jobs, media.ID, Ready)
	})
}

func TestEvictsFinishedChatsBeforeOlderDownloads(t *testing.T) {
	service(t, func(l *Limits) { l.MaxRetained = 3 }, func(t *testing.T, jobs *Service) {
		media := submit(t, jobs, "media", value("video"))
		synctest.Wait()
		chats := []Snapshot{}
		for _, name := range []string{"cai-1", "cai-2", "cai-3"} {
			chats = append(chats, submit(t, jobs, name, value(name), InLane(CAI)))
			synctest.Wait()
		}
		expectState(t, jobs, media.ID, Ready)
		if _, err := jobs.Get(chats[0].ID); apperr.Status(err) != 410 {
			t.Errorf("the oldest chat gave %v, want 410", err)
		}
		expectState(t, jobs, chats[1].ID, Ready)
	})
}

func TestShowsOnlySafeErrors(t *testing.T) {
	service(t, nil, func(t *testing.T, jobs *Service) {
		for name, tt := range map[string]struct {
			err    error
			want   string
			status int
		}{
			"client error":   {apperr.New(422, "Lagu terlalu panjang."), "Lagu terlalu panjang.", 422},
			"server error":   {apperr.New(503, "internal address 10.0.0.1"), "Gagal menyiapkan media. Coba lagi nanti.", 503},
			"other error":    {errors.New("--cookies /private/path"), "Gagal menyiapkan media. Coba lagi nanti.", 500},
			"Lens challenge": {apperr.New(503, "Google Lens requires additional verification"), "Google Lens requires additional verification", 503},
		} {
			job := submit(t, jobs, name, func(context.Context) (Result, error) { return nil, tt.err })
			synctest.Wait()
			failed, _ := json.Marshal(expectState(t, jobs, job.ID, Failed))
			if want := fmt.Sprintf(`"error":%q,"errorStatus":%d}`, tt.want, tt.status); !strings.HasSuffix(string(failed), want) {
				t.Errorf("%s: %s, want it to end with %s", name, failed, want)
			}
		}
		job := submit(t, jobs, "panic", func(context.Context) (Result, error) { panic("boom") })
		synctest.Wait()
		if failed := expectState(t, jobs, job.ID, Failed); failed.ErrorStatus != 500 {
			t.Errorf("a panic has status %d, want 500", failed.ErrorStatus)
		}
	})
}

func TestDeadlineCancelsWorkButKeepsItsSlot(t *testing.T) {
	service(t, func(l *Limits) { l.Concurrency = 1 }, func(t *testing.T, jobs *Service) {
		gate := make(chan struct{})
		var signal context.Context
		disposed := false
		job := submit(t, jobs, "timeout", func(ctx context.Context) (Result, error) {
			signal = ctx
			<-gate
			return Player{Value: "late", Dispose: func() { disposed = true }}, nil
		})
		time.Sleep(126 * time.Second)
		expectState(t, jobs, job.ID, Processing)
		time.Sleep(jobs.limits.Timeout)
		synctest.Wait()
		if failed := expectState(t, jobs, job.ID, Failed); signal.Err() == nil || !strings.Contains(failed.Error, "batas waktu 9 menit") || failed.ErrorStatus != 504 {
			t.Errorf("after the deadline: %v, %q with status %d", signal.Err(), failed.Error, failed.ErrorStatus)
		}
		next := submit(t, jobs, "next", value("next"))
		synctest.Wait()
		expectState(t, jobs, next.ID, Queued)
		close(gate)
		synctest.Wait()
		expectState(t, jobs, next.ID, Ready)
		expectState(t, jobs, job.ID, Failed)
		if !disposed {
			t.Error("a result that came too late was not cleaned up")
		}
	})
}

func TestFilesExpireAfterTheirReadersFinish(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audio.mp3")
	if err := os.WriteFile(file, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	service(t, nil, func(t *testing.T, jobs *Service) {
		job := submit(t, jobs, "audio", func(context.Context) (Result, error) { return File{file, 5, "audio/mpeg"}, nil })
		synctest.Wait()
		_, release, err := jobs.acquireFile(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(jobs.limits.TTL + time.Second)
		if _, err := jobs.Get(job.ID); apperr.Status(err) != 410 {
			t.Errorf("an expired job gave %v, want 410", err)
		}
		if _, err := os.Stat(file); err != nil {
			t.Errorf("the file vanished while it was read: %v", err)
		}
		release()
		release()
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the file is still there: %v", err)
		}
	})
}

func TestRemovesOversizedFiles(t *testing.T) {
	file := filepath.Join(t.TempDir(), "big.mp3")
	if err := os.WriteFile(file, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	service(t, func(l *Limits) { l.MaxFileBytes = 4 }, func(t *testing.T, jobs *Service) {
		job := submit(t, jobs, "big", func(context.Context) (Result, error) { return File{file, 5, "audio/mpeg"}, nil })
		synctest.Wait()
		expectState(t, jobs, job.ID, Failed)
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the file is still there: %v", err)
		}
	})
}

func TestSpoolIsCleanedAtStartAndShutdown(t *testing.T) {
	directory := t.TempDir()
	spool, file := filepath.Join(directory, "jobs"), filepath.Join(directory, "audio.mp3")
	if err := os.Mkdir(spool, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(spool, strings.Repeat("a", 48)+".mp3"), filepath.Join(spool, "12345678-1234-1234-1234-123456789abc.f140.m4a.part"),
		filepath.Join(spool, "keep.txt"), file,
	} {
		if err := os.WriteFile(path, []byte("audio"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	names := func() string {
		entries, _ := os.ReadDir(spool)
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		return strings.Join(names, " ")
	}
	synctest.Test(t, func(t *testing.T) {
		jobs := New(DefaultLimits, spool)
		if got := names(); got != "keep.txt" {
			t.Errorf("after the start the spool holds %q", got)
		}
		job := submit(t, jobs, "audio", func(context.Context) (Result, error) { return File{file, 5, "audio/mpeg"}, nil })
		synctest.Wait()
		expectState(t, jobs, job.ID, Ready)
		if got := names(); got != job.ID+".mp3 keep.txt" && got != "keep.txt "+job.ID+".mp3" {
			t.Errorf("a finished job left %q in the spool", got)
		}
		jobs.Close()
		if got := names(); got != "keep.txt" {
			t.Errorf("after shutdown the spool holds %q", got)
		}
		if _, err := jobs.Submit("late", value(1)); apperr.Status(err) != 503 {
			t.Errorf("a job after shutdown gave %v, want 503", err)
		}
	})
}

func TestRoutes(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audio.mp3")
	if err := os.WriteFile(file, []byte("audio fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	jobs := New(DefaultLimits, "")
	defer jobs.Close()
	server := web.NewServer(web.Group{Prefix: "/api/jobs", Routes: jobs.Routes()})
	get := func(target string, headers ...string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("GET", target, nil)
		for i := 0; i < len(headers); i += 2 {
			request.Header.Set(headers[i], headers[i+1])
		}
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, request)
		return recorder
	}
	gate, done := make(chan struct{}), make(chan struct{})
	job := submit(t, jobs, "audio", func(context.Context) (Result, error) {
		close(done)
		<-gate
		return File{file, 13, "audio/mpeg"}, nil
	})
	<-done
	address := "/api/jobs/" + job.ID
	if response := get(address); response.Code != 200 || !strings.Contains(response.Body.String(), `"state":"processing"`) ||
		response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Retry-After") != "3" {
		t.Errorf("status: %d %s %v", response.Code, response.Body, response.Header())
	}
	if response := get(address + "/file"); response.Code != 409 {
		t.Errorf("an unfinished file gave %d", response.Code)
	}
	close(gate)
	for range 200 {
		if job, _ := jobs.Get(job.ID); job.State == Ready {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	response := get(address)
	if body := response.Body.String(); !strings.Contains(body, `"result":{"kind":"file","size":13,"mimeType":"audio/mpeg","fileUrl":"`+address+`/file"}`) || strings.Contains(body, file) {
		t.Errorf("a ready job says %s", body)
	}
	for range 2 {
		response := get(address + "/file")
		if response.Code != 200 || response.Body.String() != "audio fixture" || response.Header().Get("Content-Type") != "audio/mpeg" ||
			response.Header().Get("Content-Disposition") != `attachment; filename="audio.mp3"` || response.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("file: %d %q %v", response.Code, response.Body, response.Header())
		}
	}
	if response := get(address+"/file", "Range", "bytes=6-"); response.Code != http.StatusPartialContent || response.Body.String() != "fixture" {
		t.Errorf("a partial file gave %d %q", response.Code, response.Body)
	}
	for _, id := range []string{"zzz", strings.Repeat("a", 48), strings.Repeat("A", 48)} {
		if response := get("/api/jobs/" + id); response.Code != 410 {
			t.Errorf("job %s gave %d, want 410", id, response.Code)
		}
	}
}
