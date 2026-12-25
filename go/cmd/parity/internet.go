package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const authority = "/tmp/parity-ca.pem"

// answer is what a provider says. The first one that matches is used.
type answer struct {
	Host   string // "*" matches every host.
	Path   string // "*" at the end matches any rest; empty matches every path.
	Method string
	Query  map[string]string // Parameters that must have these values.
	Body   string            // Text the request body must contain.
	Times  int               // How often it may be used; 0 means always.

	Status  int
	Headers map[string]string
	// At most one of these is the body.
	JSON   json.RawMessage
	Text   string
	File   string // Next to the scenario file.
	Base64 string
	Size   int // That many bytes of filler.

	DelayMs int
	Drop    bool // Close the connection without an answer.
}

// program stands in for a command-line program: a shell script that gets the
// real arguments.
type program struct {
	Name   string // yt-dlp, python or tesseract.
	Args   string // Regular expression the arguments must match.
	Script string
}

// internet is every provider, their DNS and the fake programs.
type internet struct {
	address   netip.Addr
	directory string
	key       *ecdsa.PrivateKey
	root      *x509.Certificate

	lock         sync.Mutex
	scenario     scenario
	used         map[int]int
	server       *server
	requests     []string
	certificates map[string]*tls.Certificate
}

func newInternet() *internet {
	web := &internet{certificates: map[string]*tls.Certificate{}}
	web.address = ownAddress()
	web.key, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "parity"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	encoded, err := x509.CreateCertificate(rand.Reader, template, template, &web.key.PublicKey, web.key)
	check(err)
	web.root, err = x509.ParseCertificate(encoded)
	check(err)
	check(os.WriteFile(authority, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: encoded}), 0o644))

	names, err := net.ListenPacket("udp", "127.0.0.1:53")
	check(err)
	go web.serveNames(names)
	for _, port := range []string{"80", "443", "20129"} {
		listener, err := net.Listen("tcp", "0.0.0.0:"+port)
		check(err)
		server := &http.Server{Handler: http.HandlerFunc(web.provide), ErrorLog: log.New(io.Discard, "", 0)}
		if port == "443" {
			listener = tls.NewListener(listener, &tls.Config{GetCertificate: web.certificate, NextProtos: []string{"http/1.1"}})
		}
		go server.Serve(listener)
	}
	control, err := net.Listen("tcp", "127.0.0.1:21000")
	check(err)
	go http.Serve(control, http.HandlerFunc(web.program))
	return web
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

// ownAddress is the public-looking address of this container, so the checks
// against private networks stay in force.
func ownAddress() netip.Addr {
	addresses, err := net.InterfaceAddrs()
	check(err)
	for _, address := range addresses {
		if prefix, err := netip.ParsePrefix(address.String()); err == nil && prefix.Addr().Is4() &&
			!prefix.Addr().IsPrivate() && !prefix.Addr().IsLoopback() && !netip.MustParsePrefix("100.64.0.0/10").Contains(prefix.Addr()) {
			return prefix.Addr()
		}
	}
	log.Fatal("this container has no public-looking address")
	return netip.Addr{}
}

// serveNames answers every name with the address of this container.
func (web *internet) serveNames(connection net.PacketConn) {
	buffer := make([]byte, 1500)
	for {
		size, from, err := connection.ReadFrom(buffer)
		if err != nil {
			return
		}
		var message dnsmessage.Message
		if message.Unpack(buffer[:size]) != nil || len(message.Questions) != 1 {
			continue
		}
		message.Response, message.RecursionAvailable, message.Additionals = true, true, nil
		if question := message.Questions[0]; strings.HasSuffix(question.Name.String(), ".invalid.") {
			message.RCode = dnsmessage.RCodeNameError
		} else if question.Type == dnsmessage.TypeA {
			message.Answers = []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{Name: question.Name, Class: question.Class, TTL: 1},
				Body:   &dnsmessage.AResource{A: web.address.As4()},
			}}
		}
		if packed, err := message.Pack(); err == nil {
			_, _ = connection.WriteTo(packed, from)
		}
	}
}

func (web *internet) certificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	web.lock.Lock()
	defer web.lock.Unlock()
	if known := web.certificates[hello.ServerName]; known != nil {
		return known, nil
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), DNSNames: []string{hello.ServerName},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	encoded, err := x509.CreateCertificate(rand.Reader, template, web.root, &web.key.PublicKey, web.key)
	if err != nil {
		return nil, err
	}
	certificate := &tls.Certificate{Certificate: [][]byte{encoded, web.root.Raw}, PrivateKey: web.key}
	web.certificates[hello.ServerName] = certificate
	return certificate, nil
}

// start begins a scenario for one server.
func (web *internet) start(server *server, scenario scenario) {
	web.lock.Lock()
	defer web.lock.Unlock()
	web.server, web.scenario, web.used, web.requests = server, scenario, map[int]int{}, nil
}

// taken returns what the server asked for since the last call. The order of
// parallel requests is chance, so the list is sorted.
func (web *internet) taken() []string {
	web.lock.Lock()
	defer web.lock.Unlock()
	requests := web.requests
	web.requests = nil
	sort.Strings(requests)
	return requests
}

// Headers that say something about the client library, not about the request.
var libraryHeaders = []string{"Accept-Encoding", "Connection", "Content-Length", "Sec-Fetch-Mode", "Transfer-Encoding"}

func (web *internet) provide(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	record := []string{r.Method + " " + scheme + "://" + r.Host + r.URL.RequestURI()}
	for name, values := range r.Header {
		if !slices.Contains(libraryHeaders, name) {
			record = append(record, "  "+name+": "+strings.Join(values, ", "))
		}
	}
	sort.Strings(record[1:])
	if len(body) > 0 {
		record = append(record, "  "+shorten(string(body)))
	}

	web.lock.Lock()
	choice := web.choose(r, string(body))
	if choice == nil {
		record = append(record, "  (no answer in the scenario)")
	}
	web.requests = append(web.requests, web.server.anonymous(strings.Join(record, "\n")))
	directory := web.directory
	web.lock.Unlock()

	if choice == nil {
		w.WriteHeader(http.StatusTeapot)
		return
	}
	time.Sleep(time.Duration(choice.DelayMs) * time.Millisecond)
	if choice.Drop {
		panic(http.ErrAbortHandler)
	}
	content := []byte(choice.Text)
	switch {
	case choice.JSON != nil:
		content = choice.JSON
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	case choice.File != "":
		var err error
		content, err = os.ReadFile(filepath.Join(directory, choice.File))
		check(err)
	case choice.Base64 != "":
		content, _ = base64.StdEncoding.DecodeString(choice.Base64)
	case choice.Size > 0:
		content = bytes.Repeat([]byte("x"), choice.Size)
	}
	for name, value := range choice.Headers {
		w.Header().Set(name, value)
	}
	if choice.Status != 0 {
		w.WriteHeader(choice.Status)
	}
	_, _ = w.Write(content)
}

// choose finds the answer for a request. The caller holds the lock.
func (web *internet) choose(r *http.Request, body string) *answer {
	for i, candidate := range web.scenario.Upstream {
		prefix, open := strings.CutSuffix(candidate.Path, "*")
		if (candidate.Host != "*" && candidate.Host != r.Host) || (candidate.Method != "" && candidate.Method != r.Method) ||
			(candidate.Path != "" && r.URL.Path != candidate.Path && (!open || !strings.HasPrefix(r.URL.Path, prefix))) ||
			!strings.Contains(body, candidate.Body) || (candidate.Times > 0 && web.used[i] >= candidate.Times) {
			continue
		}
		matches := true
		for name, value := range candidate.Query {
			matches = matches && r.URL.Query().Get(name) == value
		}
		if matches {
			web.used[i]++
			return &web.scenario.Upstream[i]
		}
	}
	return nil
}

// program tells a fake program what to do.
func (web *internet) program(w http.ResponseWriter, r *http.Request) {
	var call struct {
		Name string
		Args []string
	}
	check(json.NewDecoder(r.Body).Decode(&call))
	web.lock.Lock()
	defer web.lock.Unlock()
	web.requests = append(web.requests, web.server.anonymous("RUN "+call.Name+" "+strings.Join(call.Args, " ")))
	for _, candidate := range web.scenario.Programs {
		if candidate.Name == call.Name && regexp.MustCompile(candidate.Args).MatchString(strings.Join(call.Args, " ")) {
			_, _ = io.WriteString(w, candidate.Script)
			return
		}
	}
	_, _ = io.WriteString(w, "echo 'no such program in the scenario' >&2; exit 64")
}

// runProgram is what a server starts in place of a real program.
func runProgram(name string, args []string) {
	call, _ := json.Marshal(map[string]any{"Name": name, "Args": args})
	response, err := http.Post("http://127.0.0.1:21000/", "application/json", bytes.NewReader(call))
	check(err)
	script, err := io.ReadAll(response.Body)
	check(err)
	command := exec.Command("/bin/sh", append([]string{"-c", string(script), name}, args...)...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	if command.Run() != nil {
		os.Exit(max(command.ProcessState.ExitCode(), 1))
	}
}
