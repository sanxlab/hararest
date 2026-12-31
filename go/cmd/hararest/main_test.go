package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary becomes the server when it is started with this variable.
const serve = "HARAREST_TEST_SERVE"

func TestMain(m *testing.M) {
	if os.Getenv(serve) != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

// process is a running server.
type process struct {
	*exec.Cmd
	address string
	log     io.Reader
	lines   *bufio.Scanner
}

const key = "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"

// start runs the server with these settings until the test ends.
func start(t *testing.T, settings ...string) *process {
	t.Helper()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	free.Close()
	_, port, _ := net.SplitHostPort(address)

	server := exec.Command(os.Args[0])
	server.Dir = t.TempDir()
	server.Env = append(settings, serve+"=1", "PORT="+port, "API_KEYS="+key, "TMP_DIR="+server.Dir, "PATH="+os.Getenv("PATH"))
	log, err := server.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	limit := time.AfterFunc(30*time.Second, func() { server.Process.Kill() })
	t.Cleanup(func() {
		limit.Stop()
		server.Process.Kill()
	})
	started := &process{Cmd: server, address: address, log: log, lines: bufio.NewScanner(log)}
	started.waitFor(t, "Server running")
	return started
}

// waitFor reads the log until it mentions text.
func (p *process) waitFor(t *testing.T, text string) {
	t.Helper()
	for p.lines.Scan() {
		if strings.Contains(p.lines.Text(), text) {
			return
		}
	}
	t.Fatalf("the server ended before it logged %q", text)
}

// Heroku can send SIGTERM more than once. A request that is under way is
// answered all the same, and the server ends as if nothing went wrong.
func TestRepeatedSignalsDoNotCutRequests(t *testing.T) {
	server := start(t)

	// The server cannot answer before it has the whole body.
	client, err := net.Dial("tcp", server.address)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	fmt.Fprintf(client, "POST /api/quote/generate HTTP/1.1\r\nHost: test\r\nX-API-Key: %s\r\n"+
		"Content-Type: application/json\r\nContent-Length: 2\r\nExpect: 100-continue\r\n\r\n", key)
	answers := bufio.NewReader(client)
	if line, err := answers.ReadString('\n'); err != nil || !strings.Contains(line, "100 Continue") {
		t.Fatalf("the server does not wait for the body: %q, %v", line, err)
	}
	answers.ReadString('\n')

	server.Process.Signal(syscall.SIGTERM)
	server.waitFor(t, "Shutting down")
	for range 3 {
		server.Process.Signal(syscall.SIGTERM)
		time.Sleep(20 * time.Millisecond)
	}
	io.WriteString(client, "{}")
	response, err := http.ReadResponse(answers, nil)
	if err != nil {
		t.Errorf("the request was cut: %v", err)
	} else if response.StatusCode != http.StatusBadRequest {
		t.Errorf("got status %d", response.StatusCode)
	}
	io.Copy(io.Discard, server.log)
	if err := server.Wait(); err != nil {
		t.Errorf("the server ended with %v", err)
	}
}

func TestVisitsTheBot(t *testing.T) {
	visits := make(chan string, 1)
	bot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { visits <- r.Method + " " + r.URL.Path }))
	defer bot.Close()
	server := start(t, "RPG_UPSTREAM_URL="+bot.URL)
	select {
	case visit := <-visits:
		if visit != "GET /health" {
			t.Errorf("the bot got %q", visit)
		}
	case <-time.After(5 * time.Second):
		t.Error("the server did not visit the bot")
	}
	server.Process.Signal(syscall.SIGTERM)
	io.Copy(io.Discard, server.log)
	if err := server.Wait(); err != nil {
		t.Errorf("the server ended with %v", err)
	}
}
