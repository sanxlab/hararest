package netguard

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

func TestSafeRejectsPrivateTransitionAndReservedAddresses(t *testing.T) {
	for _, address := range []string{
		"127.0.0.1", "169.254.169.254", "10.0.0.1", "100.64.0.1", "0.0.0.0", "224.0.0.1", "255.255.255.255",
		"::1", "::127.0.0.1", "::ffff:127.0.0.1", "::ffff:a9fe:a9fe",
		"64:ff9b::7f00:1", "64:ff9b:1::a00:1", "100::1",
		"2001::1", "2001:2::1", "2001:10::1", "2001:20::1", "2001:db8::1",
		"2002:7f00:1::1", "3ffe::1", "3fff::1", "4000::1",
		"fc00::1", "fe80::1", "fec0::1", "ff02::1", "2606:4700::1111%lo",
	} {
		if Safe(netip.MustParseAddr(address)) {
			t.Errorf("Safe(%s) = true, want false", address)
		}
	}
	if Safe(netip.Addr{}) {
		t.Error("the zero address is not safe")
	}
}

func TestSafeAllowsPublicAddresses(t *testing.T) {
	for _, address := range []string{"1.1.1.1", "93.184.216.34", "::ffff:1.1.1.1", "2606:4700:4700::1111", "2001:4860:4860::8888"} {
		if !Safe(netip.MustParseAddr(address)) {
			t.Errorf("Safe(%s) = false, want true", address)
		}
	}
}

// resolver answers every lookup with the given addresses.
func resolver(addresses ...string) func(context.Context, string) ([]netip.Addr, error) {
	return func(context.Context, string) ([]netip.Addr, error) {
		if len(addresses) == 0 {
			return nil, errors.New("no such host")
		}
		var found []netip.Addr
		for _, address := range addresses {
			found = append(found, netip.MustParseAddr(address))
		}
		return found, nil
	}
}

func TestAssertPublic(t *testing.T) {
	for name, tt := range map[string]struct {
		url     string
		hosts   []string
		found   []string
		status  int
		message string
	}{
		"public address":        {url: "https://Example.com:443/a?b=c", found: []string{"93.184.216.34"}},
		"allowed subdomain":     {url: "https://www.example.com/", hosts: []string{"example.com"}, found: []string{"1.1.1.1"}},
		"not a URL":             {url: "example", status: 400, message: "Invalid URL format"},
		"no host":               {url: "https:///path", status: 400, message: "Invalid URL format"},
		"other protocol":        {url: "ftp://example.com/", status: 400, message: "Invalid URL protocol. Only HTTP and HTTPS are allowed."},
		"credentials":           {url: "https://user:pass@example.com/", status: 400, message: "URL credentials and non-standard ports are not allowed."},
		"custom port":           {url: "https://example.com:8443/", status: 400, message: "URL credentials and non-standard ports are not allowed."},
		"other host":            {url: "https://evilexample.com/", hosts: []string{"example.com"}, status: 403, message: "Domain evilexample.com is not allowed."},
		"unknown host":          {url: "https://example.com/", status: 400, message: "DNS resolution failed for domain: example.com"},
		"private address":       {url: "https://example.com/", found: []string{"10.0.0.1"}, status: 403, message: "Target URL resolves to a private or restricted IP address."},
		"one private answer":    {url: "https://example.com/", found: []string{"93.184.216.34", "fec0::1"}, status: 403, message: "Target URL resolves to a private or restricted IP address."},
		"control characters":    {url: "https://example.com/\r\nHost: other", status: 400, message: "Invalid URL format"},
		"surrounding blanks":    {url: "  https://example.com/  ", found: []string{"1.1.1.1"}},
		"bracketed IPv6 target": {url: "https://[::1]/", found: []string{"::1"}, status: 403, message: "Target URL resolves to a private or restricted IP address."},
	} {
		t.Run(name, func(t *testing.T) {
			client := &Client{Lookup: resolver(tt.found...)}
			_, err := client.AssertPublic(t.Context(), tt.url, tt.hosts)
			if tt.status == 0 {
				if err != nil {
					t.Fatalf("AssertPublic() = %v, want no error", err)
				}
				return
			}
			if apperr.Status(err) != tt.status || err == nil || err.Error() != tt.message {
				t.Errorf("AssertPublic() = %d %v, want %d %q", apperr.Status(err), err, tt.status, tt.message)
			}
		})
	}
}

func TestParseURLWritesAddressesLikeBrowsers(t *testing.T) {
	for raw, want := range map[string]string{
		`https://example.com/a b?q=two words&x="é"&done=%20`: "https://example.com/a%20b?q=two%20words&x=%22%C3%A9%22&done=%20",
		" https://WWW.Example.com:443 ":                      "https://www.example.com/",
		"HTTP://example.com:80/a/./b/../c%2Fd?":              "http://example.com/a/c%2Fd?",
		"http://example.com:443/../x#Part":                   "http://example.com:443/x#Part",
		"https://user:Secret@Example.com":                    "https://user:Secret@example.com/",
		"https://[2001:DB8::1]:443/":                         "https://[2001:db8::1]/",
		"ftp://Example.com:21/a/../b":                        "ftp://Example.com:21/a/../b",
		"https://@example.com:/a":                            "https://example.com/a",
		"http://:@example.com:8080/a":                        "http://example.com:8080/a",
	} {
		parsed, err := ParseURL(raw)
		if err != nil {
			t.Fatal(raw, err)
		}
		if got := parsed.String(); got != want {
			t.Errorf("ParseURL(%q) = %s, want %s", raw, got, want)
		}
	}
	for _, raw := range []string{"", "example.com/a", "//example.com", "https://exa mple.com"} {
		if parsed, err := ParseURL(raw); err == nil {
			t.Errorf("ParseURL(%q) = %s, want an error", raw, parsed)
		}
	}
}

// The address check belongs to the connection: the first DNS answer proves
// nothing about the one used to connect.
func TestConnectionRefusesAnAnswerThatChangedToAPrivateAddress(t *testing.T) {
	private := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a private server was reached")
	}))
	defer private.Close()
	_, port, _ := net.SplitHostPort(private.Listener.Addr().String())

	client := New()
	client.Lookup = resolver("93.184.216.34")
	if _, err := client.AssertPublic(t.Context(), "http://example.com/", nil); err != nil {
		t.Fatal(err)
	}
	client.Lookup = resolver("127.0.0.1")
	_, err := client.Do(t.Context(), Request{URL: "http://example.com:" + port + "/"})
	if !errors.Is(err, ErrRestricted) {
		t.Errorf("Do() = %v, want ErrRestricted", err)
	}
}

// answer makes a client whose requests are answered by handler, without network.
func answer(handler http.HandlerFunc) *Client {
	client := New()
	client.Lookup = resolver("93.184.216.34")
	client.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		handler(recorder, r)
		return recorder.Result(), r.Context().Err()
	})
	return client
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDo(t *testing.T) {
	client := answer(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/echo":
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("X-Seen", r.Method+" "+r.Header.Get("X-Test")+" "+string(body))
			_, _ = io.WriteString(w, "Hello 🌏")
		case "/large":
			_, _ = io.WriteString(w, strings.Repeat("x", 120))
		case "/missing":
			w.Header().Set("Cf-Mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "blocked")
		case "/moved":
			http.Redirect(w, r, "/echo", http.StatusFound)
		}
	})

	response, err := client.Do(t.Context(), Request{
		Method: "POST", URL: "https://example.com/echo", Body: []byte("a=b"), Header: map[string]string{"X-Test": "yes"},
	})
	if err != nil || string(response.Body) != "Hello 🌏" || response.Header.Get("X-Seen") != "POST yes a=b" {
		t.Errorf("Do() = %+v, %v", response, err)
	}

	if _, err := client.Do(t.Context(), Request{URL: "https://example.com/large", MaxBytes: 100}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("an oversized body gave %v, want ErrTooLarge", err)
	}
	if response, err := client.Do(t.Context(), Request{URL: "https://example.com/large", MaxBytes: 120}); err != nil || len(response.Body) != 120 {
		t.Errorf("a body of exactly the limit gave %v", err)
	}

	for path, status := range map[string]int{"/missing": 403, "/moved": 302} {
		_, err := client.Do(t.Context(), Request{URL: "https://example.com" + path})
		if failure, ok := errors.AsType[*StatusError](err); !ok || failure.Status != status {
			t.Errorf("%s gave %v, want a StatusError with %d", path, err, status)
		}
	}
	if StatusOf(errors.New("x")) != 0 {
		t.Error("StatusOf must be 0 for other errors")
	}
}

func TestDoGivesUpAfterItsTimeout(t *testing.T) {
	client := New()
	client.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	started := time.Now()
	_, err := client.Do(t.Context(), Request{URL: "https://example.com/", Timeout: 20 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > time.Second {
		t.Errorf("Do() = %v after %v, want a timeout", err, time.Since(started))
	}
}

func TestPageFollowsRedirectsOnlyOnAllowedHosts(t *testing.T) {
	client := answer(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.String() {
		case "https://short.example/x":
			http.Redirect(w, r, "https://www.example.com/post", http.StatusFound)
		case "https://www.example.com/post":
			_, _ = io.WriteString(w, "page")
		case "https://short.example/evil":
			http.Redirect(w, r, "https://evil.test/", http.StatusFound)
		case "https://short.example/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "https://short.example/nowhere":
			w.WriteHeader(http.StatusFound)
		default:
			t.Errorf("unexpected request to %s", r.URL)
		}
	})
	hosts := []string{"short.example", "example.com"}

	page, err := client.Page(t.Context(), Request{URL: "https://short.example/x"}, hosts)
	if err != nil || string(page.Body) != "page" || page.URL.String() != "https://www.example.com/post" {
		t.Errorf("Page() = %+v, %v", page, err)
	}
	for path, want := range map[string]struct {
		status  int
		message string
	}{
		"/evil":    {403, "Domain evil.test is not allowed."},
		"/loop":    {502, "Too many upstream redirects."},
		"/nowhere": {502, "Upstream redirect has no location."},
	} {
		_, err := client.Page(t.Context(), Request{URL: "https://short.example" + path}, hosts)
		if apperr.Status(err) != want.status || err.Error() != want.message {
			t.Errorf("%s gave %v, want %q", path, err, want.message)
		}
	}
}

func TestMediaSize(t *testing.T) {
	length := "1234"
	client := answer(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("method = %s, want HEAD", r.Method)
		}
		if accept, agent := r.Header.Get("Accept"), r.Header.Get("User-Agent"); accept != "*/*" || agent != "node-fetch/1.0 (+https://github.com/bitinn/node-fetch)" {
			t.Errorf("Accept is %q and User-Agent %q, not what media servers have always seen", accept, agent)
		}
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		w.Header()["Content-Length"] = []string{length}
	})
	if got := client.MediaSize(t.Context(), "https://cdn.example.com/video.mp4"); got != 1234 {
		t.Errorf("MediaSize() = %d, want 1234", got)
	}
	if got := client.MediaSize(t.Context(), "https://cdn.example.com/moved"); got != 0 {
		t.Errorf("a redirect gave %d, want 0", got)
	}
	for _, length = range []string{"-100", "NaN", "123abc", ""} {
		if got := client.MediaSize(t.Context(), "https://cdn.example.com/video.mp4"); got != 0 {
			t.Errorf("length %q gave %d, want 0", length, got)
		}
	}
	client.Lookup = resolver("127.0.0.1")
	length = "1234"
	if got := client.MediaSize(t.Context(), "http://localhost/private"); got != 0 {
		t.Errorf("a private URL gave %d, want 0", got)
	}
}

func TestBytesToSize(t *testing.T) {
	for bytes, want := range map[int64]string{-1: "0 B", 0: "0 B", 512: "512.0 B", 1024: "1.0 KB", 1536: "1.5 KB", 1310720: "1.3 MB", 5 << 20: "5.0 MB", 1 << 60: "1048576.0 TB"} {
		if got := BytesToSize(bytes); got != want {
			t.Errorf("BytesToSize(%d) = %q, want %q", bytes, got, want)
		}
	}
}

func TestEncodeURIComponent(t *testing.T) {
	if got, want := EncodeURIComponent("a b&c=é/(x)'~*!"), "a%20b%26c%3D%C3%A9%2F(x)'~*!"; got != want {
		t.Errorf("EncodeURIComponent() = %s, want %s", got, want)
	}
}

func TestQuery(t *testing.T) {
	if got, want := Query("q", "a b&c=é*~", "z", "", "a", "[1]:,/"), "q=a+b%26c%3D%C3%A9*%7E&z=&a=%5B1%5D%3A%2C%2F"; got != want {
		t.Errorf("Query() = %s, want %s", got, want)
	}
}
