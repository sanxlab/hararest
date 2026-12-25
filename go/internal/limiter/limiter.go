// Package limiter bounds how many expensive tasks run at once.
package limiter

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

// ErrBusy means a task could not start in time.
var ErrBusy = apperr.New(503, "Server sedang memproses banyak permintaan. Coba lagi sebentar lagi.")

// Limiter runs a few tasks at once and keeps a short queue in order of
// arrival. A caller that finds the queue full, or waits too long, gets ErrBusy
// so it does not outlive its own client.
type Limiter struct {
	concurrency, maxQueued int
	maxWait                time.Duration

	lock    sync.Mutex
	active  int
	waiting []chan struct{}
}

func New(concurrency, maxQueued int, maxWait time.Duration) *Limiter {
	return &Limiter{concurrency: concurrency, maxQueued: maxQueued, maxWait: maxWait}
}

// Stats reports how many tasks run and wait.
func (l *Limiter) Stats() (active, queued int) {
	l.lock.Lock()
	defer l.lock.Unlock()
	return l.active, len(l.waiting)
}

func (l *Limiter) Do(ctx context.Context, task func() error) error {
	return l.DoWithin(ctx, l.maxWait, task)
}

// DoWithin is Do for a caller on a tighter deadline.
func (l *Limiter) DoWithin(ctx context.Context, wait time.Duration, task func() error) error {
	if err := l.acquire(ctx, wait); err != nil {
		return err
	}
	defer l.release()
	return task()
}

func (l *Limiter) acquire(ctx context.Context, wait time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.lock.Lock()
	if l.active < l.concurrency {
		l.active++
		l.lock.Unlock()
		return nil
	}
	if len(l.waiting) >= l.maxQueued {
		l.lock.Unlock()
		return ErrBusy
	}
	turn := make(chan struct{})
	l.waiting = append(l.waiting, turn)
	l.lock.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	err := error(ErrBusy)
	select {
	case <-turn:
		return nil
	case <-timer.C:
	case <-ctx.Done():
		err = ctx.Err()
	}
	l.lock.Lock()
	place := slices.Index(l.waiting, turn)
	if place >= 0 {
		l.waiting = slices.Delete(l.waiting, place, place+1)
	}
	l.lock.Unlock()
	if place < 0 {
		l.release() // The turn came at the same moment.
	}
	return err
}

func (l *Limiter) release() {
	l.lock.Lock()
	defer l.lock.Unlock()
	if len(l.waiting) == 0 {
		l.active--
		return
	}
	// Hand the slot to the next waiter; active stays the same.
	close(l.waiting[0])
	l.waiting = l.waiting[1:]
}
