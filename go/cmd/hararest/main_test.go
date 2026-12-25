package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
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

// Heroku can send SIGTERM more than once. A request that is under way is
// answered all the same, and the server ends as if nothing went wrong.
func TestRepeatedSignalsDoNotCutRequests(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	free.Close()
	_, port, _ := net.SplitHostPort(address)
	key := strings.Repeat("k", 32)

	server := exec.Command(os.Args[0])
	server.Dir = t.TempDir()
	server.Env = []string{serve + "=1", "PORT=" + port, "API_KEYS=" + key, "TMP_DIR=" + server.Dir, "PATH=" + os.Getenv("PATH")}
	log, err := server.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer server.Process.Kill()
	defer time.AfterFunc(30*time.Second, func() { server.Process.Kill() }).Stop()
	lines := bufio.NewScanner(log)
	waitFor := func(text string) {
		t.Helper()
		for lines.Scan() {
			if strings.Contains(lines.Text(), text) {
				return
			}
		}
		t.Fatalf("the server ended before it logged %q", text)
	}
	waitFor("Server running")

	// The server cannot answer before it has the whole body.
	client, err := net.Dial("tcp", address)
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
	waitFor("Shutting down")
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
	io.Copy(io.Discard, log)
	if err := server.Wait(); err != nil {
		t.Errorf("the server ended with %v", err)
	}
}
