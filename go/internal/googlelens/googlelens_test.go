package googlelens

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/config"
	"github.com/sanxlab/hararest/go/internal/jobs"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const found = `{"mode":"visual","lensPage":"https://lens.example/?a=1&b=<2>","aiResponse":"é \" 😀","visualMatches":[{"title":"Match","width":1.5,"new":null}],"imagesOnPage":[],"externalLinks":[]}`

func newQueue(t *testing.T) *jobs.Service {
	queue := jobs.New(jobs.DefaultLimits, t.TempDir())
	t.Cleanup(queue.Close)
	return queue
}

func handler(settings config.Lens, queue *jobs.Service) http.Handler {
	return web.NewServer(
		web.Group{Prefix: "/api/google-lens", Use: []web.Middleware{web.JSONBody, web.ImageBody(10 << 20), web.ValidateQuery}, Routes: New(settings, true, queue).Routes()},
		web.Group{Prefix: "/api/jobs", Routes: queue.Routes()},
	)
}

func send(server http.Handler, target, contentType, key string, body []byte) *httptest.ResponseRecorder {
	request := httptest.NewRequest("POST", "/api/google-lens"+target, bytes.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	return recorder
}

// follow waits for a job and returns its state and what comes after it.
func follow(t *testing.T, server http.Handler, location string) (state, rest string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, httptest.NewRequest("GET", location, nil))
		var answer struct{ Data struct{ State string } }
		_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
		if state = answer.Data.State; state != "queued" && state != "processing" {
			_, rest, _ = strings.Cut(strings.TrimSpace(recorder.Body.String()), `"pollAfterMs":`)
			_, rest, _ = strings.Cut(rest, ",")
			return state, rest
		}
	}
	t.Fatal("the job did not end")
	return "", ""
}

func TestSearchIsAJob(t *testing.T) {
	var requests []*http.Request
	var picture []byte
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r)
		picture, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"status":"success","data":`+found+`}`)
	}))
	defer worker.Close()
	server := handler(config.Lens{WorkerURL: worker.URL + "/base//?x=1&mode=ai", WorkerToken: "token", AccessID: "id", AccessSecret: "hidden"}, newQueue(t))

	const key = "lens-test-key-123456"
	answer := send(server, "", "image/PNG; a=b", key, pngSample())
	location := answer.Header().Get("Location")
	if answer.Code != 202 || !strings.HasPrefix(location, "/api/jobs/") || answer.Header().Get("Cache-Control") != "no-store" || answer.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d %v %s", answer.Code, answer.Header(), answer.Body)
	}
	if state, rest := follow(t, server, location); state != "ready" || rest != `"result":{"kind":"data","data":`+found+`}}}` {
		t.Errorf("the job is %s with %s", state, rest)
	}
	if again := send(server, "?mode=visual", "image/png", key, pngSample()); again.Header().Get("Location") != location {
		t.Errorf("the same key gave %s and %s", location, again.Header().Get("Location"))
	}
	if other := send(server, "?mode=ai", "image/png", key, pngSample()); other.Code != 409 {
		t.Errorf("the same key for another mode gave %d", other.Code)
	}
	if len(requests) != 1 {
		t.Fatalf("the worker got %d requests", len(requests))
	}
	sent := requests[0]
	if sent.Method != "POST" || sent.URL.String() != "/base/api/google-lens?mode=visual&x=1" || !bytes.HasPrefix(picture, []byte("\xff\xd8\xff")) {
		t.Errorf("sent %s %s with %d bytes", sent.Method, sent.URL, len(picture))
	}
	for name, want := range map[string]string{
		"Authorization": "Bearer token", "Content-Type": "image/jpeg", "CF-Access-Client-Id": "id", "CF-Access-Client-Secret": "hidden",
		"Accept": "*/*", "Accept-Language": "*", "Sec-Fetch-Mode": "cors", "User-Agent": "node",
	} {
		if got := sent.Header.Get(name); got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
}

func TestRefusesBeforeQueueing(t *testing.T) {
	server := handler(config.Lens{}, newQueue(t))
	for _, test := range []struct {
		target, contentType, key string
		body                     []byte
		status                   int
		message                  string
	}{
		{"", "", "", pngSample(), 415, "Content-Type must be image/jpeg, image/png, or image/webp."},
		{"", "image/gif", "", pngSample(), 415, "Content-Type must be image/jpeg, image/png, or image/webp."},
		{"", "application/json", "", []byte(`{"url":"x"}`), 415, "Content-Type must be image/jpeg, image/png, or image/webp."},
		{"", "image/png", "", nil, 400, "Image request body is required."},
		{"?mode=bad", "image/png", "", nil, 400, "Image request body is required."},
		{"?mode=bad", "image/png", "", pngSample(), 400, "mode must be either ai or visual."},
		{"?mode=AI", "image/png", "", pngSample(), 400, "mode must be either ai or visual."},
		{"", "image/png", "short", pngSample(), 400, "Idempotency-Key harus terdiri dari 16–128 huruf, angka, _ atau -."},
	} {
		answer := send(server, test.target, test.contentType, test.key, test.body)
		if answer.Code != test.status || !strings.Contains(answer.Body.String(), `"message":"`+test.message+`"`) {
			t.Errorf("%s %s: got %d %s", test.target, test.contentType, answer.Code, answer.Body)
		}
	}
}

func check(t *testing.T, name string, result json.RawMessage, err error, status int, message string) {
	t.Helper()
	if message == "" {
		if err != nil || strings.TrimSpace(string(result)) != found {
			t.Errorf("%s: got %s, %v", name, result, err)
		}
	} else if err == nil || apperr.Status(err) != status || err.Error() != message {
		t.Errorf("%s: got %d %v, want %d %s", name, apperr.Status(err), err, status, message)
	}
}

func TestAnswersOfTheWorker(t *testing.T) {
	const invalid, unavailable = "Google Lens worker returned an invalid response.", "Google Lens worker is temporarily unavailable."
	for _, test := range []struct {
		name, mode, body string
		status           int
		want             int
		message          string
	}{
		{"found", "visual", `{"status":"success","data":` + found + `}`, 200, 0, ""},
		{"another mode", "ai", `{"status":"success","data":` + found + `}`, 200, 502, invalid},
		{"not successful", "visual", `{"status":"fail","data":` + found + `}`, 200, 502, invalid},
		{"no data", "visual", `{"status":"success"}`, 200, 502, invalid},
		{"no list", "visual", `{"status":"success","data":{"mode":"visual","visualMatches":[],"imagesOnPage":[]}}`, 200, 502, invalid},
		{"not a list", "visual", `{"status":"success","data":{"mode":"visual","visualMatches":{},"imagesOnPage":[],"externalLinks":[]}}`, 200, 502, invalid},
		{"nothing", "visual", ``, 200, 502, invalid},
		{"a page", "visual", `<html>`, 503, 502, invalid},
		{"refused with a reason", "visual", `{"detail":"Gambar terlalu besar."}`, 413, 413, "Gambar terlalu besar."},
		{"refused with a list", "visual", `{"detail":[{"loc":["query"]}]}`, 422, 422, unavailable},
		{"verification", "visual", `{"detail":"Google Lens requires additional verification"}`, 503, 503, "Google Lens requires additional verification"},
		{"status of another kind", "visual", `{"detail":"Slow down."}`, 429, 502, "Slow down."},
		{"broken", "visual", `{}`, 500, 502, unavailable},
		{"redirect", "visual", `{}`, 302, 503, "Google Lens worker is unavailable."},
		{"too long", "visual", `"` + strings.Repeat("a", 2<<20) + `"`, 200, 502, "Google Lens response exceeded the size limit."},
	} {
		worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/")
			w.WriteHeader(test.status)
			_, _ = io.WriteString(w, test.body)
		}))
		result, err := New(config.Lens{WorkerURL: worker.URL, WorkerToken: "token"}, true, nil).search(t.Context(), pngSample(), test.mode)
		check(t, test.name, result, err, test.want, test.message)
		worker.Close()
	}
}

func TestSettingsOfTheWorker(t *testing.T) {
	for _, test := range []struct {
		name     string
		settings config.Lens
		message  string
	}{
		{"nothing", config.Lens{}, "Google Lens worker is not configured."},
		{"no token", config.Lens{WorkerURL: "http://127.0.0.1:1"}, "Google Lens worker authentication is not configured."},
		{"half a login", config.Lens{WorkerURL: "http://127.0.0.1:1", WorkerToken: "token", AccessID: "id"}, "Cloudflare Access credentials are incomplete."},
		{"other half", config.Lens{WorkerURL: "http://127.0.0.1:1", WorkerToken: "token", AccessSecret: "hidden"}, "Cloudflare Access credentials are incomplete."},
		{"no URL", config.Lens{WorkerURL: "worker", WorkerToken: "token"}, "Google Lens worker URL is invalid."},
		{"no host", config.Lens{WorkerURL: "http://", WorkerToken: "token"}, "Google Lens worker URL is invalid."},
		{"other protocol", config.Lens{WorkerURL: "ftp://127.0.0.1/", WorkerToken: "token"}, "Google Lens worker URL is invalid."},
		{"login in the URL", config.Lens{WorkerURL: "http://user:password@127.0.0.1/", WorkerToken: "token"}, "Google Lens worker URL is invalid."},
		{"not listening", config.Lens{WorkerURL: "http://127.0.0.1:1", WorkerToken: "token"}, "Google Lens worker is unavailable."},
	} {
		result, err := New(test.settings, true, nil).search(t.Context(), pngSample(), "visual")
		check(t, test.name, result, err, 503, test.message)
	}
}

func TestWorkerThatHangs(t *testing.T) {
	release := make(chan struct{})
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer worker.Close()
	defer close(release)
	service := New(config.Lens{WorkerURL: worker.URL, WorkerToken: "token"}, true, nil)
	service.patience = 50 * time.Millisecond
	result, err := service.search(t.Context(), pngSample(), "visual")
	check(t, "worker", result, err, 504, "Google Lens search timed out. Try again later.")
}

func TestLocalBrowser(t *testing.T) {
	for _, test := range []struct {
		name, script string
		status       int
		message      string
	}{
		{"found", `[ $# = 4 ] && [ "$1" = lens.py ] && [ "$3 $4" = "--mode visual" ] && [ "$GOOGLE_LENS_PROFILE_DIR" = /profile ] && [ -z "${GOOGLE_LENS_CHROMIUM+set}" ] && [ -z "$BOT_API_KEY" ] || exit 9
[ "$(head -c 3 "$2" | od -An -tx1 | tr -d ' ')" = ffd8ff ] && echo '` + strings.ReplaceAll(found, "'", "") + `'`, 0, ""},
		{"verification", `echo "Halaman SORRY" >&2; exit 1`, 503, "Google Lens meminta verifikasi tambahan. Coba lagi nanti."},
		{"broken", `echo Traceback >&2; exit 1`, 502, "Google Lens is temporarily unavailable."},
		{"no JSON", `echo found`, 502, "Google Lens returned an invalid response."},
		{"no lists", `echo '{"mode":"visual"}'`, 502, "Google Lens returned an invalid response."},
		{"too long", `head -c 3000000 /dev/zero`, 502, "Google Lens response exceeded the size limit."},
		{"hanging", `sleep 20`, 504, "Google Lens search timed out. Try again later."},
	} {
		folder := t.TempDir()
		t.Setenv("TMPDIR", folder)
		t.Setenv("BOT_API_KEY", "secret")
		python := filepath.Join(t.TempDir(), "python")
		if err := os.WriteFile(python, []byte("#!/bin/sh\n"+test.script), 0o755); err != nil {
			t.Fatal(err)
		}
		service := New(config.Lens{Python: python, Script: "lens.py", ProfileDirectory: "/profile"}, false, nil)
		if test.name == "hanging" {
			service.patience = 50 * time.Millisecond
		}
		result, err := service.search(t.Context(), pngSample(), "visual")
		check(t, test.name, result, err, test.status, test.message)
		if left, _ := filepath.Glob(filepath.Join(folder, "*")); left != nil {
			t.Errorf("%s: temporary files stayed behind: %v", test.name, left)
		}
	}
	result, err := New(config.Lens{Python: "/no/python"}, false, nil).search(t.Context(), pngSample(), "visual")
	check(t, "no program", result, err, 503, "Google Lens browser is unavailable.")
}
