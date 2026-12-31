package youtube

import (
	"log/slog"
	"slices"
	"sync"
	"time"
)

// stallGuard notices when downloads keep failing because of the connection. A
// long-lived dyno can reach a state where YouTube still answers metadata
// requests but every media download stalls or is cut off. A fresh dyno has
// another address and can recover, so after several such downloads in a row the
// guard asks for a graceful restart.
type stallGuard struct {
	threshold int // 0 disables the guard.
	started   time.Time
	restart   func()

	lock   sync.Mutex
	streak int
	videos []string // The different ones of the streak.
	asked  bool
}

// Never restart a young process: if downloads stall right after boot, a restart
// did not help and repeating it would only cause a crash loop.
const minUptime = 10 * time.Minute

func (g *stallGuard) succeeded() {
	g.lock.Lock()
	defer g.lock.Unlock()
	g.streak, g.videos = 0, nil
}

// failed counts a bad connection. Other failures, such as a private video, say
// nothing about it, so they neither count nor end the streak. One video proves
// little, because YouTube cuts off some of them everywhere (yt-dlp issue 18337).
func (g *stallGuard) failed(reason, video string) {
	g.lock.Lock()
	defer g.lock.Unlock()
	if !slices.Contains([]string{stalled, lost, unreachable}, reason) {
		return
	}
	g.streak++
	if len(g.videos) < 2 && !slices.Contains(g.videos, video) {
		g.videos = append(g.videos, video)
	}
	if g.threshold == 0 || g.asked || g.streak < g.threshold || len(g.videos) < min(g.threshold, 2) || time.Since(g.started) < minUptime {
		return
	}
	g.asked = true
	slog.Warn("YouTube downloads keep stalling; restarting the process to recover", "consecutiveFailures", g.streak)
	g.restart()
}
