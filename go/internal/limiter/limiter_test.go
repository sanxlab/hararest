package limiter

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

func TestRunsAFewTasksAndStartsWaitersInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limiter := New(2, 5, time.Minute)
		started, gates := []int{}, []chan struct{}{}
		for i := range 4 {
			gates = append(gates, make(chan struct{}))
			go func() {
				_ = limiter.Do(t.Context(), func() error { started = append(started, i); <-gates[i]; return nil })
			}()
			synctest.Wait()
		}
		if len(started) != 2 || started[0] != 0 || started[1] != 1 {
			t.Fatalf("started %v, want the first two", started)
		}
		close(gates[1])
		synctest.Wait()
		if len(started) != 3 || started[2] != 2 {
			t.Fatalf("started %v, want the third next", started)
		}
		close(gates[0])
		close(gates[2])
		synctest.Wait()
		close(gates[3])
		synctest.Wait()
		if active, queued := limiter.Stats(); len(started) != 4 || active != 0 || queued != 0 {
			t.Errorf("started %v, %d active, %d queued", started, active, queued)
		}
	})
}

func TestRefusesWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limiter := New(1, 2, time.Minute)
		gate := make(chan struct{})
		go func() { _ = limiter.Do(t.Context(), func() error { <-gate; return nil }) }()
		synctest.Wait()
		ran := func() error { t.Error("a refused task ran"); return nil }

		started := time.Now()
		if err := limiter.DoWithin(t.Context(), time.Second, ran); apperr.Status(err) != 503 || time.Since(started) != time.Second {
			t.Errorf("a hurried task gave %v after %v", err, time.Since(started))
		}
		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		if err := limiter.Do(cancelled, ran); !errors.Is(err, context.Canceled) {
			t.Errorf("a cancelled task gave %v", err)
		}
		patient := make(chan error, 2)
		for range 2 {
			go func() { patient <- limiter.Do(t.Context(), func() error { return nil }) }()
		}
		synctest.Wait()
		if err := limiter.Do(t.Context(), ran); apperr.Status(err) != 503 {
			t.Errorf("a full queue gave %v", err)
		}
		close(gate)
		if first, second := <-patient, <-patient; first != nil || second != nil {
			t.Errorf("waiting tasks gave %v and %v", first, second)
		}
	})
}

func TestFreesTheSlotOfAFailedTask(t *testing.T) {
	limiter := New(1, 0, time.Minute)
	boom := errors.New("boom")
	if err := limiter.Do(t.Context(), func() error { return boom }); err != boom {
		t.Errorf("Do() = %v, want the task's error", err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = limiter.Do(t.Context(), func() error { panic("boom") })
	}()
	if err := limiter.Do(t.Context(), func() error { return nil }); err != nil {
		t.Errorf("the slot is still taken: %v", err)
	}
}
