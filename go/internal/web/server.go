// Package web holds what every HTTP endpoint of this server shares: routing,
// answers, errors and the checks that run before a handler.
package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

// Handler answers a request, or returns an error for the server to answer.
type Handler func(http.ResponseWriter, *http.Request) error

// Middleware runs before a handler and may answer in its place.
type Middleware func(next Handler) Handler

// Route is one endpoint below a group's prefix. A segment in braces matches
// anything and is read with r.PathValue.
type Route struct {
	Method  string
	Path    string
	Handler Handler
}

// Group is a set of routes that share a prefix and checks. The checks also run
// for paths below the prefix that no route answers.
type Group struct {
	Prefix string
	Use    []Middleware
	Routes []Route
}

// Server picks the handler for a request. Paths ignore case and one trailing
// slash, and GET routes also answer HEAD.
type Server struct {
	fixed    map[string]Handler // "GET /api/path" to its handler.
	patterns []pattern
	missing  []missing // Longest prefix first.
}

type pattern struct {
	method   string
	segments []string
	handler  Handler
}

type missing struct {
	prefix  string
	handler Handler
}

// NewServer builds a server. When two groups have the same prefix, a path that
// no route answers goes through the checks of the last one.
func NewServer(groups ...Group) *Server {
	server := &Server{fixed: map[string]Handler{}}
	for _, group := range groups {
		prefix := strings.TrimSuffix(group.Prefix, "/")
		for _, route := range group.Routes {
			handler := chain(route.Handler, group.Use)
			path := prefix + strings.TrimSuffix(route.Path, "/")
			if strings.Contains(path, "{") {
				server.patterns = append(server.patterns, pattern{route.Method, strings.Split(path, "/"), handler})
			} else if key := route.Method + " " + path; server.fixed[key] == nil {
				server.fixed[key] = handler
			}
		}
		server.missing = slices.Insert(server.missing, 0, missing{prefix, chain(notFound, group.Use)})
	}
	slices.SortStableFunc(server.missing, func(a, b missing) int { return len(b.prefix) - len(a.prefix) })
	return server
}

func chain(handler Handler, use []Middleware) Handler {
	for _, middleware := range slices.Backward(use) {
		handler = middleware(handler)
	}
	return handler
}

func notFound(_ http.ResponseWriter, r *http.Request) error {
	return apperr.Newf(404, "Can't find %s on this server!", r.RequestURI)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	answer := &tracked{ResponseWriter: w}
	defer func() {
		if cause := recover(); cause == http.ErrAbortHandler {
			panic(cause)
		} else if cause != nil {
			slog.Error("Handler panicked", "error", cause, "path", r.URL.Path, "method", r.Method, "stack", string(debug.Stack()))
			fail(answer, r, apperr.HTTP(500))
		}
	}()
	if err := s.find(r)(answer, r); err != nil {
		if r.Context().Err() != nil {
			return // The client left. Nobody reads an answer, and it is no fault here.
		}
		status := apperr.Status(err)
		level := slog.LevelWarn
		if status >= 500 {
			level = slog.LevelError
		}
		slog.Log(r.Context(), level, err.Error(), "status", status, "path", r.URL.Path, "method", r.Method)
		fail(answer, r, err)
	}
}

// fail answers with an error. Cloudflare replaces the body of every 502 and
// 504 with its own page, so those are sent as 503.
func fail(w *tracked, r *http.Request, err error) {
	if w.started {
		panic(http.ErrAbortHandler) // A cut connection is the only sign left.
	}
	status, word := apperr.Status(err), "fail"
	if status >= 500 {
		word = "error"
	}
	if status == http.StatusBadGateway || status == http.StatusGatewayTimeout {
		status = http.StatusServiceUnavailable
	}
	_ = JSON(w, r, status, Failure{word, apperr.PublicMessage(err)})
}

// Failure is the body of every error answer.
type Failure struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

func (s *Server) find(r *http.Request) Handler {
	path := strings.TrimSuffix(r.URL.EscapedPath(), "/")
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	lower := strings.ToLower(path)
	if handler := s.fixed[method+" "+lower]; handler != nil {
		return handler
	}
	segments := strings.Split(path, "/")
	for _, candidate := range s.patterns {
		if candidate.method == method && candidate.matches(segments, r) {
			return candidate.handler
		}
	}
	for _, group := range s.missing {
		if group.prefix == lower || strings.HasPrefix(lower, group.prefix+"/") || group.prefix == "" {
			return group.handler
		}
	}
	return notFound
}

func (p pattern) matches(segments []string, r *http.Request) bool {
	if len(segments) != len(p.segments) {
		return false
	}
	for i, want := range p.segments {
		if want != "" && want[0] == '{' {
			if segments[i] == "" {
				return false
			}
		} else if !strings.EqualFold(want, segments[i]) {
			return false
		}
	}
	for i, want := range p.segments {
		if want != "" && want[0] == '{' {
			value, err := url.PathUnescape(segments[i])
			if err != nil {
				return false
			}
			r.SetPathValue(want[1:len(want)-1], value)
		}
	}
	return true
}

// tracked remembers whether an answer has begun.
type tracked struct {
	http.ResponseWriter
	started bool
}

func (t *tracked) WriteHeader(status int) {
	t.started = true
	t.ResponseWriter.WriteHeader(status)
}

func (t *tracked) Write(body []byte) (int, error) {
	t.started = true
	return t.ResponseWriter.Write(body)
}

// ReadFrom lets the connection copy a file without passing it through here.
func (t *tracked) ReadFrom(source io.Reader) (int64, error) {
	t.started = true
	return io.Copy(t.ResponseWriter, source)
}

// Unwrap lets http.ResponseController reach the connection.
func (t *tracked) Unwrap() http.ResponseWriter { return t.ResponseWriter }
