package youtube

import (
	"cmp"
	"context"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// homeJar is a home server that keeps a cookie jar and notes what it is asked.
type homeJar struct {
	slow     time.Duration
	lock     sync.Mutex
	jar      string
	status   int // For every answer, unless 0.
	requests []string
	saved    string
}

// change sets what follows and forgets the requests so far.
func (h *homeJar) change(jar string, status int) {
	h.lock.Lock()
	defer h.lock.Unlock()
	h.jar, h.status, h.requests = jar, status, nil
}

func (h *homeJar) asked() []string {
	h.lock.Lock()
	defer h.lock.Unlock()
	return slices.Clone(h.requests)
}

func (h *homeJar) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	time.Sleep(h.slow)
	h.lock.Lock()
	defer h.lock.Unlock()
	h.requests = append(h.requests, r.Method)
	if h.status != 0 {
		w.WriteHeader(h.status)
	} else if r.Method == "GET" {
		_, _ = io.WriteString(w, h.jar)
	} else if r.Header.Get("If-Match") != `"`+hash([]byte(h.jar))+`"` {
		w.WriteHeader(http.StatusPreconditionFailed)
	} else {
		body, _ := io.ReadAll(r.Body)
		h.jar, h.saved = string(body), r.Header.Get("Content-Type")+" "+r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *homeJar) sync(t *testing.T) *cookieSync {
	return newCookieSync(t.TempDir()+"/cookies.txt", home(h.ServeHTTP))
}

func read(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(content)
}

func TestFetchesCookies(t *testing.T) {
	for name, tt := range map[string]struct {
		jar     string
		status  int
		message string
		details map[string]any
	}{
		"new jar":      {jar("one"), 0, "Home helper cookies updated", map[string]any{}},
		"login page":   {"<html>login</html>", 0, "Home helper cookies rejected", map[string]any{"reason": "invalid_format"}},
		"broken row":   {"# Netscape HTTP Cookie File\nbroken-row\n", 0, "Home helper cookies rejected", map[string]any{"reason": "invalid_format"}},
		"no jar":       {"", 404, "Home helper cookies unavailable", map[string]any{"reason": "helper_status", "status": 404.0}},
		"server error": {"", 500, "Home helper cookies unavailable", map[string]any{"reason": "request_failed"}},
	} {
		t.Run(name, func(t *testing.T) {
			log := record(t)
			server := &homeJar{jar: tt.jar, status: tt.status}
			cookies := server.sync(t)
			good := name == "new jar"
			if cookies.refresh() != good || (read(t, cookies.path) == tt.jar) != good && tt.jar != "" {
				t.Errorf("refresh() is wrong about %q, now %q", tt.jar, read(t, cookies.path))
			}
			log.expect(t, tt.message, tt.details)
			log.refuse(t, "one", "login", "broken", "xxxx", "100.100")
			if good {
				if info, err := os.Stat(cookies.path); err != nil || info.Mode().Perm() != 0o600 {
					t.Errorf("the jar is not private: %v %v", info.Mode(), err)
				}
			}
		})
	}
}

func TestLimitsCookieRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &homeJar{jar: jar("one"), slow: time.Second}
		cookies := server.sync(t)
		shared := make(chan bool)
		for range 2 {
			go func() { shared <- cookies.refresh() }()
		}
		if a, b := <-shared, <-shared; !a || !b || len(server.asked()) != 1 {
			t.Errorf("two refreshes at once gave %v, %v with %d requests, want one shared success", a, b, len(server.asked()))
		}
		if cookies.refresh() || len(server.asked()) != 1 {
			t.Error("asked again within a minute")
		}
		// An unchanged jar at home must not undo what yt-dlp rotated here.
		if err := os.WriteFile(cookies.path, []byte(jar("rotated")), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if cookies.refresh() || read(t, cookies.path) != jar("rotated") || len(server.asked()) != 2 {
			t.Errorf("an unchanged jar gave %q after %d requests", read(t, cookies.path), len(server.asked()))
		}
	})
}

func TestRefreshesCookiesRegularly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &homeJar{jar: jar("one")}
		cookies := server.sync(t)
		cookies.start()
		synctest.Wait()
		server.change(jar("two"), 0)
		time.Sleep(29 * time.Minute)
		if read(t, cookies.path) != jar("one") {
			t.Errorf("after 29 minutes the jar is %q", read(t, cookies.path))
		}
		time.Sleep(2 * time.Minute)
		if read(t, cookies.path) != jar("two") {
			t.Errorf("after 31 minutes the jar is %q", read(t, cookies.path))
		}
		cookies.close(t.Context())
		time.Sleep(time.Hour)
		if len(server.asked()) != 1 {
			t.Errorf("went on after close: %q", server.asked())
		}
	})
}

func TestSavesRotatedCookies(t *testing.T) {
	for name, tt := range map[string]struct {
		local, home string
		status      int
		early       bool // Close comes before the delay is over.
		want        string
		requests    []string
		message     string
		details     map[string]any
	}{
		"rotated":       {local: jar("rotated"), want: jar("rotated"), requests: []string{"PUT"}, message: "Home helper cookies saved", details: map[string]any{}},
		"at the end":    {local: jar("rotated"), early: true, want: jar("rotated"), requests: []string{"PUT"}, message: "Home helper cookies saved", details: map[string]any{}},
		"unchanged":     {local: jar("one"), want: jar("one")},
		"logged out":    {local: loggedOut, want: jar("one"), message: "Home helper cookies not saved", details: map[string]any{"reason": "login_missing"}},
		"broken":        {local: "broken", want: jar("one")},
		"newer at home": {local: jar("rotated"), home: jar("uploaded"), want: jar("uploaded"), requests: []string{"PUT", "GET"}, message: "Home helper cookies changed at home; pulling", details: map[string]any{}},
		"refused":       {local: jar("rotated"), status: 403, want: jar("one"), requests: []string{"PUT"}, message: "Home helper cookies not saved", details: map[string]any{"reason": "helper_status", "status": 403.0}},
		"down":          {local: jar("rotated"), status: 500, want: jar("one"), requests: []string{"PUT"}, message: "Home helper cookies not saved", details: map[string]any{"reason": "request_failed"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				log := record(t)
				server := &homeJar{jar: jar("one")}
				cookies := server.sync(t)
				cookies.refresh()
				if err := os.WriteFile(cookies.path, []byte(tt.local), 0o600); err != nil {
					t.Fatal(err)
				}
				server.change(cmp.Or(tt.home, jar("one")), tt.status)
				cookies.changed()
				cookies.changed() // Only one request follows.
				if !tt.early {
					time.Sleep(saveDelay - time.Second)
					if len(server.asked()) > 0 {
						t.Errorf("saved too early: %q", server.asked())
					}
					time.Sleep(2 * time.Second)
				}
				cookies.close(t.Context())
				requests := server.asked()
				if server.jar != tt.want || !slices.Equal(requests, tt.requests) {
					t.Errorf("home has %q after %q, want %q after %q", server.jar, requests, tt.want, tt.requests)
				}
				if tt.home != "" && read(t, cookies.path) != tt.home {
					t.Errorf("the newer jar was not adopted: %q", read(t, cookies.path))
				}
				if want := "text/plain; charset=utf-8 Bearer " + strings.Repeat("x", 43); server.jar == tt.local && tt.requests != nil && server.saved != want {
					t.Errorf("saved with %q, want %q", server.saved, want)
				}
				if tt.message != "" {
					log.expect(t, tt.message, tt.details)
				}
				log.refuse(t, "rotated", "uploaded", "SAPISID", "xxxx")
			})
		})
	}
}

// Heroku stops Tailscale together with the server, so by then it is too late.
func TestSavesSoonAfterUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &homeJar{jar: jar("one")}
		cookies := server.sync(t)
		cookies.refresh()
		if err := os.WriteFile(cookies.path, []byte(jar("rotated")), 0o600); err != nil {
			t.Fatal(err)
		}
		cookies.changed()
		time.Sleep(20 * time.Second)
		synctest.Wait()
		if server.jar != jar("rotated") {
			t.Errorf("after 20 seconds home has %q", server.jar)
		}
	})
}

// Without this, a login that YouTube ended here stays lost until the next start.
func TestTakesTheJarFromHomeAfterALogout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &homeJar{jar: jar("one")}
		cookies := server.sync(t)
		cookies.refresh()
		if err := os.WriteFile(cookies.path, []byte(loggedOut), 0o600); err != nil {
			t.Fatal(err)
		}
		cookies.changed()
		time.Sleep(minRefreshPause) // The save came long before.
		if !cookies.refresh() || read(t, cookies.path) != jar("one") {
			t.Errorf("still has %q", read(t, cookies.path))
		}
	})
}

func TestSavesOnlyOverAKnownVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &homeJar{jar: jar("one")}
		cookies := server.sync(t)
		if err := os.WriteFile(cookies.path, []byte(jar("local")), 0o600); err != nil {
			t.Fatal(err)
		}
		cookies.changed()
		cookies.close(t.Context())
		if len(server.asked()) > 0 {
			t.Errorf("wrote over an unknown version: %q", server.asked())
		}
	})
}

func TestSavesWhatYtDlpRotated(t *testing.T) {
	server := &homeJar{jar: jar("one")}
	s := setup(t, `[ "$1" = --cookies ] && cp "$0.jar" "$2"; echo '{"id": "x"}'`, func(o *Options) { o.Helper = home(server.ServeHTTP) })
	if err := os.WriteFile(s.settings.Path+".jar", []byte(jar("rotated")), 0o600); err != nil {
		t.Fatal(err)
	}
	if !s.cookies.refresh() {
		t.Fatal("got no cookies from home")
	}
	if _, err := s.Info(t.Context(), video); err != nil {
		t.Fatal(err)
	}
	s.Close(t.Context())
	if server.jar != jar("rotated") {
		t.Errorf("home has %q", server.jar)
	}
}

func TestRunsWithoutHomeHelper(t *testing.T) {
	s := setup(t, quoted(described))
	s.Start()
	if err := os.WriteFile(s.settings.CookiePath, []byte(jar("local")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Info(t.Context(), video); err != nil || s.cookies.refresh() || s.cookies.waiting != nil {
		t.Errorf("Info() = %v; the sync works without a helper", err)
	}
	s.Close(context.Background())
}

func TestStallGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restarts, videos := 0, 0
		guard := func(threshold int) *stallGuard {
			return &stallGuard{threshold: threshold, started: time.Now(), restart: func() { restarts++ }}
		}
		fail := func(g *stallGuard, times int) {
			for range times {
				videos++
				g.failed(stalled, strconv.Itoa(videos))
			}
		}
		disabled, young := guard(0), guard(3)
		fail(young, 5)
		if restarts != 0 {
			t.Error("restarted a young process")
		}
		time.Sleep(minUptime)
		fail(disabled, 5)
		if restarts != 0 {
			t.Error("a disabled guard restarted the process")
		}
		log := record(t)
		fail(young, 3)
		if restarts != 1 {
			t.Errorf("%d restarts, want one", restarts)
		}
		log.expect(t, "YouTube downloads keep stalling; restarting the process to recover", map[string]any{"consecutiveFailures": 6.0})

		restarts = 0
		well := guard(3)
		time.Sleep(minUptime)
		fail(well, 2)
		well.succeeded()
		fail(well, 2)
		well.failed("extractor_failed", "private")
		if restarts != 0 {
			t.Error("a success did not end the streak")
		}
		fail(well, 1)
		if restarts != 1 {
			t.Error("another failure ended the streak")
		}

		// Some videos never download anywhere. A restart does not change that.
		restarts = 0
		stubborn, single := guard(3), guard(1)
		time.Sleep(minUptime)
		for range 5 {
			stubborn.failed(lost, "broken")
		}
		if restarts != 0 {
			t.Error("one broken video restarted the process")
		}
		stubborn.failed(lost, "another")
		if restarts != 1 {
			t.Error("a second video did not count")
		}
		single.failed(lost, "any")
		if restarts != 2 {
			t.Error("a limit of one failure needs more than one")
		}
	})
}
