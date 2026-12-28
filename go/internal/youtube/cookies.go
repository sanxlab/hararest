package youtube

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sanxlab/hararest/go/internal/config"
	"github.com/sanxlab/hararest/go/internal/homehelper"
)

const (
	refreshInterval = 30 * time.Minute
	minRefreshPause = time.Minute
	// Short, because Heroku stops Tailscale together with the server. What still
	// waits at that moment does not get home anymore.
	saveDelay = 15 * time.Second
)

// cookieSync keeps the cookie jar of yt-dlp in step with the home helper:
//   - a cookie uploaded to the home server gets here without a new setting or a
//     restart;
//   - cookies that yt-dlp rotated are written back, so a restart does not fall
//     back to a stale session.
//
// The helper accepts a jar only for the version it holds (If-Match), so a
// manual upload at home always wins. The jar never appears in logs or errors.
type cookieSync struct {
	path   string
	helper *homehelper.Helper
	stop   func() // Ends the regular refresh.

	saving sync.Mutex // Held while the jar is written back.

	lock      sync.Mutex // Guards what follows.
	pulling   *pull
	refreshed time.Time
	version   string      // Hash of the jar at home, as far as we know.
	waiting   *time.Timer // Set while a change waits to be written back.
}

func newCookieSync(path string, helper *homehelper.Helper) *cookieSync {
	return &cookieSync{path: path, helper: helper, stop: func() {}}
}

func (c *cookieSync) start() {
	if !c.helper.Configured() {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	c.stop = stop
	go func() {
		ticker := time.NewTicker(refreshInterval)
		defer ticker.Stop()
		for {
			c.refresh()
			select {
			case <-ticker.C:
			case <-ctx.Done():
				return
			}
		}
	}()
}

func (c *cookieSync) close(ctx context.Context) {
	c.stop()
	c.save(ctx)
}

// pull is a request for the jar that several callers may wait for.
type pull struct {
	done    chan struct{}
	updated bool
}

// refresh fetches the jar from home and reports whether there is a new one
// now. Callers that come together share one request.
func (c *cookieSync) refresh() bool {
	if !c.helper.Configured() {
		return false
	}
	c.lock.Lock()
	if shared := c.pulling; shared != nil {
		c.lock.Unlock()
		<-shared.done
		return shared.updated
	}
	if time.Since(c.refreshed) < minRefreshPause {
		c.lock.Unlock()
		return false
	}
	current := &pull{done: make(chan struct{})}
	c.pulling, c.refreshed = current, time.Now()
	c.lock.Unlock()

	current.updated = c.fetch()
	c.lock.Lock()
	c.pulling = nil
	c.lock.Unlock()
	close(current.done)
	return current.updated
}

func (c *cookieSync) fetch() bool {
	const unavailable = "Home helper cookies unavailable"
	answer, err := c.helper.Do(context.Background(), homehelper.Request{
		Method: "GET", Path: "/cookies", Timeout: 10 * time.Second, MaxBytes: config.MaxCookieFileBytes,
	})
	switch {
	case err != nil:
		slog.Warn(unavailable, "reason", "request_failed")
		return false
	case answer.Status != 200:
		slog.Warn(unavailable, "reason", "helper_status", "status", answer.Status)
		return false
	case !config.IsNetscapeCookieFile(answer.Body):
		slog.Warn("Home helper cookies rejected", "reason", "invalid_format")
		return false
	}
	version := hash(answer.Body)
	c.lock.Lock()
	defer c.lock.Unlock()
	// Unchanged at home: keep the local jar, which may hold newer rotations.
	if _, err := os.Stat(c.path); err == nil && version == c.version {
		return false
	}
	if err := replace(c.path, answer.Body); err != nil {
		slog.Warn(unavailable, "reason", "request_failed")
		return false
	}
	c.version = version
	slog.Info("Home helper cookies updated")
	return true
}

func hash(jar []byte) string {
	sum := sha256.Sum256(jar)
	return hex.EncodeToString(sum[:])
}

// replace changes a private file in one step, so yt-dlp never reads half of it.
func replace(path string, content []byte) error {
	temporary := filepath.Join(filepath.Dir(path), fmt.Sprintf(".%s.%d.tmp", filepath.Base(path), os.Getpid()))
	if err := os.WriteFile(temporary, content, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// changed is called after yt-dlp used the jar. It waits a while to write
// several changes back at once.
func (c *cookieSync) changed() {
	if !c.helper.Configured() {
		return
	}
	c.lock.Lock()
	defer c.lock.Unlock()
	if c.waiting == nil {
		c.waiting = time.AfterFunc(saveDelay, func() { c.save(context.Background()) })
	}
}

// save writes the jar back when a change is waiting for that.
func (c *cookieSync) save(ctx context.Context) {
	c.saving.Lock()
	defer c.saving.Unlock()
	c.lock.Lock()
	waiting, version := c.waiting, c.version
	c.waiting = nil
	c.lock.Unlock()
	if waiting == nil {
		return
	}
	waiting.Stop()
	jar, err := os.ReadFile(c.path)
	// Without a known version, this could overwrite a newer jar at home.
	if err != nil || version == "" || !config.IsNetscapeCookieFile(jar) || hash(jar) == version {
		return
	}
	const refused = "Home helper cookies not saved"
	if !config.HasYouTubeLogin(jar, time.Now()) {
		slog.Warn(refused, "reason", "login_missing")
		c.lock.Lock()
		c.version = "" // So the next refresh takes the jar from home again.
		c.lock.Unlock()
		return
	}
	answer, err := c.helper.Do(ctx, homehelper.Request{
		Method: "PUT", Path: "/cookies", Body: jar, Timeout: 10 * time.Second, MaxBytes: config.MaxCookieFileBytes,
		Header: map[string]string{"Content-Type": "text/plain; charset=utf-8", "If-Match": `"` + version + `"`},
	})
	switch {
	case err != nil:
		slog.Warn(refused, "reason", "request_failed")
	case answer.Status == 200 || answer.Status == 204:
		c.lock.Lock()
		c.version = hash(jar)
		c.lock.Unlock()
		slog.Info("Home helper cookies saved")
	case answer.Status == 412: // Somebody uploaded a newer jar at home.
		slog.Info("Home helper cookies changed at home; pulling")
		c.lock.Lock()
		c.refreshed = time.Time{}
		c.lock.Unlock()
		c.refresh()
	default:
		slog.Warn(refused, "reason", "helper_status", "status", answer.Status)
	}
}
