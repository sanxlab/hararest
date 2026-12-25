package youtube

import (
	"log/slog"
	"sync"
	"time"
)

// stallGuard notices when downloads keep stalling. A long-lived dyno can reach
// a state where YouTube still answers metadata requests but every media
// download stalls until it times out. A fresh dyno recovers, so after several
// stalled downloads in a row the guard asks for a graceful restart.
type stallGuard struct {
	threshold int // 0 disables the guard.
	started   time.Time
	restart   func()

	lock   sync.Mutex
	streak int
	asked  bool
}

// Never restart a young process: if downloads stall right after boot, a restart
// did not help and repeating it would only cause a crash loop.
const minUptime = 10 * time.Minute

func (g *stallGuard) succeeded() {
	g.lock.Lock()
	defer g.lock.Unlock()
	g.streak = 0
}

// failed counts a stall. Other failures, such as a private video, say nothing
// about the connection, so they neither count nor end the streak.
func (g *stallGuard) failed(reason string) {
	g.lock.Lock()
	defer g.lock.Unlock()
	if reason != stalled {
		return
	}
	g.streak++
	if g.threshold == 0 || g.asked || g.streak < g.threshold || time.Since(g.started) < minUptime {
		return
	}
	g.asked = true
	slog.Warn("YouTube downloads keep stalling; restarting the process to recover", "consecutiveTimeouts", g.streak)
	g.restart()
}
