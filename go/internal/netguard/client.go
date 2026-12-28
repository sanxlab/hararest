package netguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

const (
	defaultTimeout  = 15 * time.Second
	defaultMaxBytes = 5 << 20
	maxRedirects    = 5
)

// ErrTooLarge means an answer is longer than the caller accepts.
var ErrTooLarge = errors.New("upstream response exceeds the size limit")

// Client makes requests to public addresses only. It checks the address of
// every connection it opens, never uses a proxy and never follows a redirect
// by itself.
type Client struct {
	HTTP   *http.Client
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

func New() *Client {
	client := &Client{Lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}}
	client.HTTP = &http.Client{
		Transport: &http.Transport{
			DialContext:         client.dial,
			TLSHandshakeTimeout: 10 * time.Second,
			MaxConnsPerHost:     64,
			MaxIdleConns:        128,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     15 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return client
}

// dial connects to an address it has checked itself, so a DNS answer that
// changed since AssertPublic cannot lead anywhere else.
func (c *Client) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addresses, err := c.addresses(ctx, host)
	if err != nil {
		return nil, err
	}
	// Heroku has no IPv6 route, and every provider here answers over IPv4.
	slices.SortStableFunc(addresses, func(a, b netip.Addr) int { return a.Unmap().BitLen() - b.Unmap().BitLen() })
	for i, candidate := range addresses {
		dialer := net.Dialer{KeepAlive: 30 * time.Second}
		if i < len(addresses)-1 {
			dialer.Timeout = 3 * time.Second // Leave time for the next address.
		}
		var connection net.Conn
		if connection, err = dialer.DialContext(ctx, network, net.JoinHostPort(candidate.String(), port)); err == nil {
			return connection, nil
		}
	}
	return nil, err
}

// Request describes an outgoing request. The zero values mean GET, no body, a
// 15 s timeout and an answer of at most 5 MB.
type Request struct {
	Method   string
	URL      string
	Header   map[string]string
	Body     []byte
	Timeout  time.Duration
	MaxBytes int64
}

type Response struct {
	Status int
	Header http.Header
	Body   []byte
	URL    *url.URL
}

// JSON decodes the body into target.
func (r *Response) JSON(target any) error { return json.Unmarshal(r.Body, target) }

// StatusError is an answer outside the 2xx range.
type StatusError struct{ Response }

func (e *StatusError) Error() string {
	return fmt.Sprintf("upstream answered with status %d", e.Status)
}

// StatusOf is the status of the answer that made a request fail, or 0 when it
// failed for another reason.
func StatusOf(err error) int {
	if failure, ok := errors.AsType[*StatusError](err); ok {
		return failure.Status
	}
	return 0
}

// Do sends one request and reads the whole answer. Anything but a 2xx status
// is a *StatusError.
func (c *Client) Do(ctx context.Context, request Request) (*Response, error) {
	timeout := request.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	answer, err := c.Open(ctx, request)
	if err != nil {
		return nil, err
	}
	defer answer.Body.Close()
	limit := request.MaxBytes
	if limit == 0 {
		limit = defaultMaxBytes
	}
	body, err := ReadLimited(answer, limit)
	if err != nil {
		return nil, err
	}
	response := Response{Status: answer.StatusCode, Header: answer.Header, Body: body, URL: answer.Request.URL}
	if response.Status < 200 || response.Status > 299 {
		return nil, &StatusError{response}
	}
	return &response, nil
}

// Open sends one request and leaves reading the answer, and checking its
// status, to the caller. ctx must last until the body has been read; Timeout
// and MaxBytes are not used.
func (c *Client) Open(ctx context.Context, request Request) (*http.Response, error) {
	target, err := ParseURL(request.URL)
	if err != nil {
		return nil, err
	}
	method := request.Method
	if method == "" {
		method = http.MethodGet
	}
	outgoing, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(request.Body))
	if err != nil {
		return nil, err
	}
	// What providers have always seen from this server.
	outgoing.Header.Set("Accept", "application/json, text/plain, */*")
	outgoing.Header.Set("User-Agent", "axios/1.23.0")
	if method == http.MethodPost && request.Body != nil {
		outgoing.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for name, value := range request.Header {
		outgoing.Header.Set(name, value)
	}
	answer, err := c.HTTP.Do(outgoing)
	if err != nil {
		return nil, err
	}
	if answer.Request == nil {
		answer.Request = outgoing
	}
	return answer, nil
}

// ReadLimited reads a body of at most limit bytes, whatever length it claims.
func ReadLimited(response *http.Response, limit int64) ([]byte, error) {
	if response.ContentLength > limit {
		return nil, ErrTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, ErrTooLarge
	}
	return body, nil
}

// Page fetches a page that may redirect. Short links need that, but every
// step must stay on a public address of one of hosts.
func (c *Client) Page(ctx context.Context, request Request, hosts []string) (*Response, error) {
	return c.Follow(ctx, request, hosts, func(*url.URL) bool { return false })
}

// Follow is Page for links that only have to be resolved. A redirect to an
// address that found accepts ends it: the response has that URL and nothing
// else, because nobody asked its server.
func (c *Client) Follow(ctx context.Context, request Request, hosts []string, found func(*url.URL) bool) (*Response, error) {
	for range maxRedirects + 1 {
		if _, err := c.AssertPublic(ctx, request.URL, hosts); err != nil {
			return nil, err
		}
		response, err := c.Do(ctx, request)
		failure, ok := errors.AsType[*StatusError](err)
		if !ok || !slices.Contains([]int{301, 302, 303, 307, 308}, failure.Status) {
			return response, err
		}
		location := failure.Header.Get("Location")
		if location == "" {
			return nil, apperr.New(502, "Upstream redirect has no location.")
		}
		next, err := failure.URL.Parse(location)
		if err != nil {
			return nil, apperr.New(502, "Upstream redirect has no location.")
		}
		if found(next) {
			return &Response{URL: next}, nil
		}
		request.URL = next.String()
	}
	return nil, apperr.New(502, "Too many upstream redirects.")
}

// MediaSize asks for the size of a public file; 0 means unknown.
func (c *Client) MediaSize(ctx context.Context, raw string) int64 {
	if _, err := c.AssertPublic(ctx, raw, nil); err != nil {
		return 0
	}
	response, err := c.Do(ctx, Request{
		Method: http.MethodHead, URL: raw, Timeout: 10 * time.Second, MaxBytes: math.MaxInt64 - 1,
		// Media servers have always seen another client than the other providers.
		Header: map[string]string{"Accept": "*/*", "User-Agent": "node-fetch/1.0 (+https://github.com/bitinn/node-fetch)"},
	})
	if err != nil {
		return 0
	}
	size, err := strconv.ParseUint(response.Header.Get("Content-Length"), 10, 53)
	if err != nil {
		return 0
	}
	return int64(size)
}

// BytesToSize writes a file size for people, such as "1.5 MB".
func BytesToSize(size int64) string {
	if size <= 0 {
		return "0 B"
	}
	units := []string{"B", "KB", "MB", "GB", "TB"}
	value, unit := float64(size), 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %s", math.Floor(value*10+0.5)/10, units[unit])
}

// Query writes name and value pairs in their order, like URLSearchParams.
func Query(pairs ...string) string {
	var query strings.Builder
	for i, text := range pairs {
		if i > 0 {
			query.WriteByte("&="[i%2])
		}
		// The two differ only in how they write these characters.
		query.WriteString(strings.NewReplacer("%2A", "*", "~", "%7E").Replace(url.QueryEscape(text)))
	}
	return query.String()
}

// EncodeURIComponent escapes text exactly like the JavaScript function.
func EncodeURIComponent(text string) string {
	const hex = "0123456789ABCDEF"
	var escaped strings.Builder
	for i := range len(text) {
		switch char := text[i]; {
		case 'a' <= char && char <= 'z', 'A' <= char && char <= 'Z', '0' <= char && char <= '9',
			strings.IndexByte("-_.!~*'()", char) >= 0:
			escaped.WriteByte(char)
		default:
			escaped.Write([]byte{'%', hex[char>>4], hex[char&15]})
		}
	}
	return escaped.String()
}
