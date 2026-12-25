package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

var apiKey = strings.Repeat("k", 40)

// request is one call to both servers.
type request struct {
	Name    string
	Method  string // GET, or POST when there is a body.
	Path    string
	Headers map[string]string
	// At most one of these is the body.
	JSON   json.RawMessage
	Text   string
	File   string // Next to the scenario file.
	Base64 string

	Job    bool // Follow the job this starts and compare its result too.
	WaitMs int  // Wait before sending.
}

// outcome is all a request did.
type outcome struct {
	answers []reply
	asked   []string
}

type reply struct {
	status  int
	headers map[string]string
	body    string
}

type server struct {
	name     string
	port     int
	command  []string
	internet *internet
	process  *exec.Cmd
	clients  int
}

func (s *server) directory() string { return "/tmp/parity-" + s.name }

func (s *server) url(path string) string { return fmt.Sprintf("http://127.0.0.1:%d%s", s.port, path) }

func (s *server) restart(settings map[string]string) {
	s.stop()
	check(os.RemoveAll(s.directory()))
	programs := filepath.Join(s.directory(), "bin")
	check(os.MkdirAll(programs, 0o755))
	own, err := os.Executable()
	check(err)
	for _, name := range []string{"yt-dlp", "python", "tesseract"} {
		check(os.Symlink(own, filepath.Join(programs, name)))
	}
	s.process = exec.Command(s.command[0], s.command[1:]...)
	s.process.Dir = "/app"
	s.process.Env = []string{
		"PATH=" + programs + ":" + os.Getenv("PATH"), "HOME=" + s.directory(), "TMP_DIR=" + filepath.Join(s.directory(), "tmp"),
		fmt.Sprintf("PORT=%d", s.port), "NODE_ENV=production", "API_KEYS=" + apiKey, "TRUST_PROXY_HOPS=1", "XDG_CACHE_HOME=/tmp/parity-cache",
		"YTDLP_PATH=" + filepath.Join(programs, "yt-dlp"), "PYTHON_BIN=" + filepath.Join(programs, "python"),
		"YTDLP_COOKIES_PATH=" + filepath.Join(s.directory(), "cookies.txt"),
		"NODE_EXTRA_CA_CERTS=" + authority, "SSL_CERT_FILE=" + authority,
	}
	for name, value := range settings {
		s.process.Env = append(s.process.Env, name+"="+strings.ReplaceAll(value, "{dir}", s.directory()))
	}
	output, err := os.Create(filepath.Join(s.directory(), "log"))
	check(err)
	defer output.Close()
	s.process.Stdout, s.process.Stderr = output, output
	check(s.process.Start())
	if !wait(30*time.Second, func() bool {
		response, err := http.Get(s.url("/health"))
		if err == nil {
			response.Body.Close()
		}
		return err == nil
	}) {
		content, _ := os.ReadFile(output.Name())
		log.Fatalf("the %s server did not start:\n%s", s.name, content)
	}
}

func (s *server) stop() {
	if s.process != nil {
		_ = s.process.Process.Signal(syscall.SIGTERM)
		_ = s.process.Wait()
		s.process = nil
	}
}

func (s *server) send(call request) outcome {
	time.Sleep(time.Duration(call.WaitMs) * time.Millisecond)
	s.clients++
	first := s.exchange(call)
	result := outcome{answers: []reply{first}}
	if call.Job && first.status == http.StatusAccepted {
		address := first.headers["Location"]
		var state struct{ Data struct{ State string } }
		wait(60*time.Second, func() bool {
			first = s.exchange(request{Path: address})
			_ = json.Unmarshal([]byte(first.body), &state)
			return state.Data.State != "queued" && state.Data.State != "processing"
		})
		result.answers = append(result.answers, first)
		if strings.Contains(first.body, `"kind":"file"`) {
			result.answers = append(result.answers, s.exchange(request{Path: address + "/file"}))
		}
	}
	result.asked = s.internet.taken()
	for i, answer := range result.answers {
		result.answers[i].body = s.anonymous(answer.body)
		for name, value := range answer.headers {
			answer.headers[name] = s.anonymous(value)
		}
	}
	return result
}

func (s *server) exchange(call request) reply {
	var body []byte
	switch {
	case call.JSON != nil:
		body = call.JSON
	case call.Text != "":
		body = []byte(call.Text)
	case call.File != "":
		var err error
		body, err = os.ReadFile(filepath.Join(s.internet.directory, call.File))
		check(err)
	case call.Base64 != "":
		body, _ = base64.StdEncoding.DecodeString(call.Base64)
	}
	method := call.Method
	if method == "" {
		method = http.MethodGet
		if body != nil {
			method = http.MethodPost
		}
	}
	outgoing, err := http.NewRequest(method, s.url(call.Path), bytes.NewReader(body))
	check(err)
	outgoing.Header.Set("X-API-Key", apiKey)
	outgoing.Header.Set("Accept-Encoding", "identity")
	// Every request comes from another client, so no rate limit gets in the way.
	outgoing.Header.Set("X-Forwarded-For", fmt.Sprintf("8.8.%d.%d", s.clients/250, s.clients%250+1))
	if call.JSON != nil {
		outgoing.Header.Set("Content-Type", "application/json")
	}
	for name, value := range call.Headers {
		if value == "" {
			outgoing.Header.Del(name)
		} else {
			outgoing.Header.Set(name, value)
		}
	}
	client := http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(outgoing)
	if err != nil {
		return reply{body: "the request failed: " + regexp.MustCompile(`127\.0\.0\.1:\d+(->[\d.:]+)?`).ReplaceAllString(err.Error(), "")}
	}
	defer response.Body.Close()
	content, err := io.ReadAll(response.Body)
	if err != nil {
		content = append(content, "\n(the connection broke)"...)
	}
	headers := map[string]string{}
	for name, values := range response.Header {
		headers[name] = strings.Join(values, ", ")
	}
	return reply{response.StatusCode, headers, string(content)}
}

var identifiers = []struct {
	pattern *regexp.Regexp
	name    string
}{
	{regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`), "<uuid>"},
	{regexp.MustCompile(`\b[0-9a-f]{48}\b`), "<job>"},
	{regexp.MustCompile(`127\.0\.0\.1:2100[12]`), "<server>"},
}

// anonymous removes what differs from one run to the next.
func (s *server) anonymous(text string) string {
	text = strings.ReplaceAll(text, s.directory(), "<dir>")
	for _, identifier := range identifiers {
		text = identifier.pattern.ReplaceAllString(text, identifier.name)
	}
	return text
}
