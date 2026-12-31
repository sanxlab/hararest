package keepawake

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
)

// bot stands in for the bot and notes when it is visited.
type bot struct {
	status int  // 200 when 0.
	hangs  bool // Never answers.

	lock   sync.Mutex
	visits []time.Duration // Since the start.
	other  []string        // Requests that a visit should not make.
}

func (b *bot) web() fakeweb.Web {
	started := time.Now()
	return fakeweb.Web{"bot.example": func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.lock.Lock()
		b.visits = append(b.visits, time.Since(started))
		if r.Method != "GET" || r.URL.String() != "https://bot.example/health" || len(body) > 0 || len(r.Header) > 0 {
			b.other = append(b.other, r.Method+" "+r.URL.String())
		}
		b.lock.Unlock()
		if b.hangs {
			<-r.Context().Done()
			return
		}
		w.WriteHeader(max(b.status, 200))
	}}
}

// watch visits the bot for a while. It returns when it did, what else it asked
// for, and the log.
func (b *bot) watch(t *testing.T, address string, duration time.Duration) (visits []time.Duration, other []string, warnings string) {
	t.Helper()
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		Visit(ctx, b.web().HTTP(), address)
		close(done)
	}()
	time.Sleep(duration)
	stop()
	<-done // It ends with its context.
	b.lock.Lock()
	defer b.lock.Unlock()
	return slices.Clone(b.visits), b.other, log.String()
}

func TestVisitsTheBotOftenEnough(t *testing.T) {
	for name, tt := range map[string]struct {
		bot      *bot
		address  string
		warnings string
	}{
		"awake":            {&bot{}, "https://bot.example", ""},
		"a trailing slash": {&bot{}, "https://bot.example/", ""},
		"starting":         {&bot{status: 503}, "https://bot.example", "status 503"},
		"not answering":    {&bot{hangs: true}, "https://bot.example", "deadline exceeded"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				visits, other, log := tt.bot.watch(t, tt.address, 24*time.Hour)
				// Heroku counts 30 minutes from the last request.
				last := time.Duration(0)
				for _, visit := range append(visits, 24*time.Hour) {
					if pause := visit - last; pause > 20*time.Minute {
						t.Errorf("nobody visited the bot for %v", pause)
					}
					last = visit
				}
				if len(visits) == 0 || visits[0] != 0 || len(visits) > 24*6+1 || other != nil {
					t.Errorf("visited at %v, with %q", visits, other)
				}
				if (log == "") != (tt.warnings == "") || !strings.Contains(log, tt.warnings) {
					t.Errorf("logged %.300s, want %q", log, tt.warnings)
				}
			})
		})
	}
}

// The server that ends while a visit is under way has nothing to complain about.
func TestEndsQuietly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hanging := &bot{hangs: true}
		if visits, _, log := hanging.watch(t, "https://bot.example", time.Second); log != "" || len(visits) != 1 {
			t.Errorf("logged %s after %d visits", log, len(visits))
		}
	})
}
