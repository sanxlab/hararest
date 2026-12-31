// Package jobs runs slow work in the background and keeps its results for a
// while, so clients can poll instead of holding a request open.
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/web"
)

type State string

const (
	Queued     State = "queued"
	Processing State = "processing"
	Ready      State = "ready"
	Failed     State = "failed"
)

// Lane separates kinds of work. Lens waits on a single browser worker; its own
// lane keeps that wait from holding the slots downloads need. Character.AI
// chats are short, many and interactive, so they are bounded separately too.
type Lane string

const (
	Media Lane = "media"
	Lens  Lane = "lens"
	CAI   Lane = "cai"
)

// Limits bounds the queue. MaxJobs counts queued and running work of every
// lane but CAI. Finished jobs stay readable for TTL and only count towards
// MaxRetained; when that is reached the oldest finished chat goes first, then
// the oldest finished job of any lane.
type Limits struct {
	Concurrency, LensConcurrency, LensMaxJobs, CAIConcurrency, CAIMaxJobs int
	MaxJobs, MaxRetained                                                  int
	Timeout, TTL                                                          time.Duration
	MaxFileBytes, MaxStoredBytes                                          int64
}

var DefaultLimits = Limits{
	Concurrency: 2, LensConcurrency: 1, LensMaxJobs: 4, CAIConcurrency: 3, CAIMaxJobs: 12,
	MaxJobs: 16, MaxRetained: 256, Timeout: 9 * time.Minute, TTL: 30 * time.Minute,
	MaxFileBytes: 256 << 20, MaxStoredBytes: 512 << 20,
}

// Work does a job. It must stop soon after ctx ends.
type Work func(ctx context.Context) (Result, error)

// Result is a File, Data or Player.
type Result interface{ describe(id string) any }

// File is a file the job service owns from now on.
type File struct {
	Path     string
	Size     int64
	MimeType string
}

type Data struct{ Value any }

// Player is a prepared player session; Dispose ends it.
type Player struct {
	Value   any
	Dispose func()
}

func (f File) describe(id string) any {
	return struct {
		Kind     string `json:"kind"`
		Size     int64  `json:"size"`
		MimeType string `json:"mimeType"`
		FileURL  string `json:"fileUrl"`
	}{"file", f.Size, f.MimeType, "/api/jobs/" + id + "/file"}
}

func (d Data) describe(string) any {
	return struct {
		Kind string `json:"kind"`
		Data any    `json:"data"`
	}{"data", d.Value}
}

func (p Player) describe(string) any {
	return struct {
		Kind   string `json:"kind"`
		Player any    `json:"player"`
	}{"player", p.Value}
}

// Snapshot is what a client may know about a job.
type Snapshot struct {
	ID          string `json:"id"`
	State       State  `json:"state"`
	CreatedAt   string `json:"createdAt"`
	ExpiresAt   string `json:"expiresAt"`
	PollAfterMs int    `json:"pollAfterMs"`
	Result      any    `json:"result,omitempty"`
	Error       string `json:"error,omitempty"`
	ErrorStatus int    `json:"errorStatus,omitempty"` // The HTTP status Error stands for.
}

type task struct {
	id, key, fingerprint string
	lane                 Lane
	state                State
	created, expires     time.Time
	ctx                  context.Context
	cancel               context.CancelFunc
	timer                *time.Timer // Ends the work, later the result.
	work                 Work
	result               Result
	err                  string
	status               int // Of err.
	readers              int
	working, removed     bool
}

// Service is a bounded queue in memory. A client that disconnects does not
// cancel its job. Job IDs are bearer tokens.
type Service struct {
	limits Limits
	spool  string

	lock    sync.Mutex
	order   []*task // By creation.
	jobs    map[string]*task
	keys    map[string]*task
	active  map[Lane]int
	stored  int64
	closed  bool
	running sync.WaitGroup
}

// New makes a service that moves finished files into the directory spool, or
// leaves them where they are when spool is empty.
func New(limits Limits, spool string) *Service {
	if spool != "" {
		if err := prepareSpool(spool); err != nil {
			slog.Warn("Could not initialize job storage", "error", err)
		}
	}
	return &Service{limits: limits, spool: spool, jobs: map[string]*task{}, keys: map[string]*task{}, active: map[Lane]int{}}
}

var ownFile = regexp.MustCompile(`^(?:[a-f0-9]{48}\.mp[34]$|[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}\.)`)

// prepareSpool removes what an earlier process left: its jobs are gone. The
// directory may hold other files, so only names this service gives count.
func prepareSpool(spool string) error {
	if err := os.MkdirAll(spool, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(spool)
	for _, entry := range entries {
		if ownFile.MatchString(entry.Name()) {
			err = errors.Join(err, os.Remove(filepath.Join(spool, entry.Name())))
		}
	}
	return err
}

type Option func(*task)

// WithKey makes a repeated request with the same key return the same job.
func WithKey(key string) Option { return func(j *task) { j.key = key } }

func InLane(lane Lane) Option { return func(j *task) { j.lane = lane } }

var keyFormat = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

// Submit queues work. fingerprint describes the request, so a key cannot be
// used for two different ones.
func (s *Service) Submit(fingerprint string, work Work, options ...Option) (Snapshot, error) {
	job := &task{id: newID(), fingerprint: fingerprint, lane: Media, state: Queued, work: work}
	for _, option := range options {
		option(job)
	}
	s.lock.Lock()
	defer s.lock.Unlock()
	if s.closed {
		return Snapshot{}, apperr.New(503, "Job service sedang dimatikan.")
	}
	if job.key != "" {
		if !keyFormat.MatchString(job.key) {
			return Snapshot{}, apperr.New(400, "Idempotency-Key harus terdiri dari 16–128 huruf, angka, _ atau -.")
		}
		if previous := s.keys[job.key]; previous != nil {
			if previous.fingerprint != fingerprint {
				return Snapshot{}, apperr.New(409, "Idempotency-Key sudah dipakai untuk permintaan berbeda.")
			}
			return previous.snapshot(), nil
		}
	}
	if err := s.makeRoom(job.lane); err != nil {
		return Snapshot{}, err
	}
	job.created = time.Now()
	job.expires = job.created.Add(s.limits.Timeout)
	job.ctx, job.cancel = context.WithCancel(context.Background())
	job.timer = time.AfterFunc(s.limits.Timeout, func() { s.expire(job) })
	s.order = append(s.order, job)
	s.jobs[job.id] = job
	if job.key != "" {
		s.keys[job.key] = job
	}
	snapshot := job.snapshot()
	s.start()
	return snapshot, nil
}

func newID() string {
	var id [24]byte
	_, _ = rand.Read(id[:]) // Never fails; it would crash the program.
	return hex.EncodeToString(id[:])
}

func (s *Service) Get(id string) (Snapshot, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	job := s.jobs[id]
	if job == nil {
		return Snapshot{}, errGone
	}
	return job.snapshot(), nil
}

var errGone = apperr.New(410, "Job tidak ditemukan atau sudah kedaluwarsa. Buat permintaan baru.")

// acquireFile lends out a finished file. It stays until release, even when
// the job expires meanwhile.
func (s *Service) acquireFile(id string) (file File, release func(), err error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	job := s.jobs[id]
	if job == nil {
		return File{}, nil, errGone
	}
	file, ok := job.result.(File)
	if job.state != Ready || !ok {
		return File{}, nil, apperr.New(409, "File job belum tersedia.")
	}
	job.readers++
	return file, sync.OnceFunc(func() {
		s.lock.Lock()
		defer s.lock.Unlock()
		if job.readers--; job.removed && job.readers == 0 {
			s.dispose(job)
		}
	}), nil
}

// Close cancels all work, waits for it to stop and removes every file.
func (s *Service) Close() {
	s.lock.Lock()
	s.closed = true
	for _, job := range slices.Clone(s.order) {
		job.cancel()
		s.remove(job)
	}
	s.lock.Unlock()
	s.running.Wait()
}

func (j *task) snapshot() Snapshot {
	snapshot := Snapshot{
		ID: j.id, State: j.state, CreatedAt: web.ISOTime(j.created), ExpiresAt: web.ISOTime(j.expires),
		PollAfterMs: 3000, Error: j.err, ErrorStatus: j.status,
	}
	if j.state == Queued {
		snapshot.PollAfterMs = 5000
	} else if j.lane == CAI {
		snapshot.PollAfterMs = 1500
	}
	if j.state == Ready && j.result != nil {
		snapshot.Result = j.result.describe(j.id)
	}
	return snapshot
}

// isActive: a job that ran out of time keeps its worker until the work stops.
func (j *task) isActive() bool {
	return j.state == Queued || j.state == Processing || j.working
}

func (s *Service) count(matches func(*task) bool) int {
	count := 0
	for _, job := range s.order {
		if job.isActive() && matches(job) {
			count++
		}
	}
	return count
}

func (s *Service) makeRoom(lane Lane) error {
	inLane := func(job *task) bool { return job.lane == lane }
	if lane == Lens && s.count(inLane) >= s.limits.LensMaxJobs {
		return apperr.New(503, "Antrean Google Lens penuh. Coba lagi nanti.")
	}
	if lane == CAI && s.count(inLane) >= s.limits.CAIMaxJobs {
		return apperr.New(503, "Antrean c.ai penuh. Coba lagi nanti.")
	}
	full := apperr.New(503, "Antrean job penuh. Coba lagi nanti.")
	if lane != CAI && s.count(func(job *task) bool { return job.lane != CAI }) >= s.limits.MaxJobs {
		return full
	}
	// Finished chats go first: the bot reads them within seconds, while a
	// finished download may still be waiting to be fetched.
	for _, evictable := range []func(*task) bool{
		func(job *task) bool { return job.lane == CAI },
		func(*task) bool { return true },
	} {
		for _, job := range slices.Clone(s.order) {
			if len(s.jobs) < s.limits.MaxRetained {
				return nil
			}
			if !job.isActive() && evictable(job) {
				s.remove(job)
			}
		}
	}
	if len(s.jobs) < s.limits.MaxRetained {
		return nil
	}
	return full
}

// start gives free workers to the oldest queued jobs. The caller holds the lock.
func (s *Service) start() {
	if s.closed {
		return
	}
	limits := map[Lane]int{Media: s.limits.Concurrency, Lens: s.limits.LensConcurrency, CAI: s.limits.CAIConcurrency}
	for _, job := range s.order {
		if job.state != Queued || s.active[job.lane] >= limits[job.lane] {
			continue
		}
		job.state, job.working = Processing, true
		s.active[job.lane]++
		work := job.work
		job.work = nil
		s.running.Go(func() { s.run(job, work) })
	}
}

func (s *Service) run(job *task, work Work) {
	defer job.cancel()
	result, err := perform(job.ctx, work)
	if file, ok := result.(File); ok && err == nil && s.spool != "" {
		kept := filepath.Join(s.spool, job.id+extension(file))
		if err = os.Rename(file.Path, kept); err == nil {
			file.Path = kept
			result = file
		}
	}

	s.lock.Lock()
	defer s.lock.Unlock()
	job.result, job.working = result, false
	s.active[job.lane]--
	defer s.start()
	if file, ok := result.(File); ok {
		s.stored += file.Size
		if err == nil && (file.Size <= 0 || file.Size > s.limits.MaxFileBytes || s.stored > s.limits.MaxStoredBytes) {
			err = errors.New("the file is empty, too large, or does not fit in the storage")
		}
	}
	switch {
	case job.removed || job.state != Processing: // Nobody waits for it any more.
		s.dispose(job)
	case err != nil:
		s.dispose(job)
		s.finish(job, Failed, publicError(err), apperr.Status(err))
		slog.Warn("Background media job failed", "lane", job.lane, "status", job.status)
	default:
		s.finish(job, Ready, "", 0)
	}
}

func perform(ctx context.Context, work Work) (result Result, err error) {
	defer func() {
		if cause := recover(); cause != nil {
			result, err = nil, fmt.Errorf("the job panicked: %v", cause)
			slog.Error("Background job panicked", "error", cause)
		}
	}()
	return work(ctx)
}

// publicError hides what extractors report: it may contain cookie paths,
// command lines and signed URLs.
func publicError(err error) string {
	own, ok := errors.AsType[*apperr.Error](err)
	if ok && (own.Status < 500 || own.Message == "Google Lens requires additional verification") {
		return own.Message
	}
	return "Gagal menyiapkan media. Coba lagi nanti."
}

// finish settles a job; its result, if any, now lives for TTL.
func (s *Service) finish(job *task, state State, message string, status int) {
	job.state, job.err, job.status = state, message, status
	job.expires = time.Now().Add(s.limits.TTL)
	job.timer.Reset(s.limits.TTL)
}

func (s *Service) expire(job *task) {
	s.lock.Lock()
	defer s.lock.Unlock()
	if job.removed {
		return
	}
	if job.state == Queued || job.state == Processing {
		job.cancel()
		job.work = nil
		s.finish(job, Failed, "Penyiapan melewati batas waktu 9 menit (termasuk antrean). Silakan coba lagi.", 504)
		return
	}
	s.remove(job)
}

func (s *Service) remove(job *task) {
	s.order = slices.DeleteFunc(s.order, func(other *task) bool { return other == job })
	delete(s.jobs, job.id)
	if job.key != "" {
		delete(s.keys, job.key)
	}
	job.removed, job.work = true, nil
	job.timer.Stop()
	if job.readers == 0 && !job.working {
		s.dispose(job)
	}
}

func (s *Service) dispose(job *task) {
	switch result := job.result.(type) {
	case File:
		s.stored -= result.Size
		if err := os.Remove(result.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("Could not clean up job file", "error", err)
		}
	case Player:
		result.Dispose()
	}
	job.result = nil
}
