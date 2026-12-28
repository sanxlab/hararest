package bilibili

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// homeTimeout covers the helper's own limits, and leaves time to ask Bilibili
// directly afterwards.
const homeTimeout = 7 * time.Second

// home sends requests for Bilibili's API and pages through the home helper,
// because Bilibili answers most of them with status 412 when they come from a
// data center. Its files and short links are open to everybody.
type home struct {
	helper *homehelper.Helper
	direct http.RoundTripper
}

// through returns client with its way to Bilibili changed.
func (h home) through(client *netguard.Client) *netguard.Client {
	h.direct = client.HTTP.Transport
	return &netguard.Client{HTTP: &http.Client{Transport: h, CheckRedirect: client.HTTP.CheckRedirect}, Lookup: client.Lookup}
}

// RoundTrip implements http.RoundTripper.
func (h home) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme == "https" && netguard.AllowedHost(request.URL.Host, []string{"bilibili.com"}) {
		if answer := h.ask(request); answer != nil {
			return answer, nil
		}
	}
	return h.direct.RoundTrip(request)
}

// ask returns what Bilibili answers at home, or nil when home cannot help.
func (h home) ask(request *http.Request) *http.Response {
	sent := map[string]string{}
	for name := range request.Header {
		sent[name] = request.Header.Get(name)
	}
	question, _ := web.Encode(struct { // Texts always encode.
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
	}{request.URL.String(), sent})
	answer, err := h.helper.Do(request.Context(), homehelper.Request{
		Method: http.MethodPost, Path: "/bilibili", Body: question, Header: map[string]string{"Content-Type": "application/json"},
		Timeout: homeTimeout, MaxBytes: 5 << 20,
	})
	if err != nil {
		slog.Warn("Bilibili home lookup failed", "error", "request_failed") // The error itself names the home server.
		return nil
	}
	status, err := strconv.Atoi(answer.Header.Get("Upstream-Status"))
	if answer.Status != http.StatusOK || err != nil {
		slog.Warn("Bilibili home lookup failed", "status", answer.Status)
		return nil
	}
	return &http.Response{
		StatusCode: status, Header: http.Header{"Location": answer.Header.Values("Upstream-Location")},
		Body: io.NopCloser(bytes.NewReader(answer.Body)), ContentLength: int64(len(answer.Body)), Request: request,
	}
}
