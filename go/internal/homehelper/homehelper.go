// Package homehelper talks to the private helper on the owner's home server,
// which serves lyrics and cookies, and looks up what Heroku does not get to see.
package homehelper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/netguard"
)

const port = "20129"

var tailnet = netip.MustParsePrefix("100.64.0.0/10")

// Helper sends its token to a tailnet address and nowhere else.
type Helper struct {
	HTTP       *http.Client
	address    *url.URL
	token      string
	configured bool
}

// New reads the settings of the helper through get.
func New(get func(name string) string) *Helper {
	raw := strings.TrimSpace(get("HOME_HELPER_URL"))
	helper := &Helper{configured: raw != "", token: strings.TrimSpace(get("HOME_HELPER_TOKEN"))}
	if address, err := url.Parse(raw); err == nil && allowed(address) {
		helper.address = address
	}
	transport := &http.Transport{IdleConnTimeout: 15 * time.Second}
	if get("TAILSCALE_AUTHKEY") != "" {
		// Heroku runs tailscaled in userspace mode; tailnet traffic uses its proxy.
		transport.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: "127.0.0.1:1056"})
	}
	helper.HTTP = &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return helper
}

func allowed(address *url.URL) bool {
	ip, err := netip.ParseAddr(address.Hostname())
	return err == nil && ip.Is4() && tailnet.Contains(ip) && address.Scheme == "http" && address.Port() == port &&
		address.User == nil && address.RawQuery == "" && address.Fragment == "" && (address.Path == "" || address.Path == "/")
}

// Configured reports whether the owner set up a helper.
func (h *Helper) Configured() bool { return h.configured }

type Request struct {
	Method, Path string
	Header       map[string]string
	Body         []byte
	Timeout      time.Duration
	MaxBytes     int64
}

type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Do returns any answer below 500, so a caller can react to 404 or 412.
func (h *Helper) Do(ctx context.Context, request Request) (*Response, error) {
	if h.address == nil {
		return nil, errors.New("invalid home helper endpoint")
	}
	if len(h.token) < 32 {
		return nil, errors.New("missing home helper token")
	}
	target := *h.address
	target.Path = request.Path
	ctx, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()
	outgoing, err := http.NewRequestWithContext(ctx, request.Method, target.String(), bytes.NewReader(request.Body))
	if err != nil {
		return nil, err
	}
	for name, value := range request.Header {
		outgoing.Header.Set(name, value)
	}
	outgoing.Header.Set("Authorization", "Bearer "+h.token)
	answer, err := h.HTTP.Do(outgoing)
	if err != nil {
		return nil, err
	}
	defer answer.Body.Close()
	body, err := netguard.ReadLimited(answer, request.MaxBytes)
	if err != nil {
		return nil, err
	}
	if answer.StatusCode >= 500 {
		return nil, fmt.Errorf("home helper answered with status %d", answer.StatusCode)
	}
	return &Response{answer.StatusCode, answer.Header, body}, nil
}

// Get returns the body of a 200 answer.
func (h *Helper) Get(ctx context.Context, path string, timeout time.Duration, maxBytes int64) ([]byte, error) {
	response, err := h.Do(ctx, Request{Method: http.MethodGet, Path: path, Timeout: timeout, MaxBytes: maxBytes})
	if err != nil {
		return nil, err
	}
	if response.Status != http.StatusOK {
		return nil, fmt.Errorf("home helper answered with status %d", response.Status)
	}
	return response.Body, nil
}
