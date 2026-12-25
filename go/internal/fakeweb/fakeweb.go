// Package fakeweb stands in for the internet in tests.
package fakeweb

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"

	"github.com/sanxlab/hararest/go/internal/netguard"
)

// Web answers requests by host. Every other host fails, but like all names it
// resolves to a public address.
type Web map[string]http.HandlerFunc

// Client returns a client for the modules under test.
func (w Web) Client() *netguard.Client {
	return &netguard.Client{HTTP: w.HTTP(), Lookup: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
	}}
}

// HTTP returns a plain client that reaches only this web.
func (w Web) HTTP() *http.Client {
	return &http.Client{Transport: w, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// RoundTrip runs the handler of the requested host.
func (w Web) RoundTrip(r *http.Request) (*http.Response, error) {
	handler := w[r.URL.Host]
	if handler == nil {
		return nil, fmt.Errorf("unexpected request to %s", r.URL.Host)
	}
	if r.Body == nil {
		r = r.Clone(r.Context())
		r.Body = http.NoBody
	}
	done := make(chan *http.Response, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler(recorder, r)
		done <- recorder.Result()
	}()
	select {
	case answer := <-done:
		answer.Request = r
		return answer, nil
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}
