package homehelper

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
)

const token = "0123456789abcdef0123456789abcdef"

func helper(address, token string) *Helper {
	return New(func(name string) string {
		return map[string]string{"HOME_HELPER_URL": address, "HOME_HELPER_TOKEN": token}[name]
	})
}

func TestSendsTheTokenOnlyToTheTailnet(t *testing.T) {
	requests := 0
	web := fakeweb.Web{"100.100.1.2:20129": func(w http.ResponseWriter, r *http.Request) {
		requests++
		body, _ := io.ReadAll(r.Body)
		if r.Method != "PUT" || r.URL.Path != "/cookies" || r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("If-Match") != `"x"` || string(body) != "jar" {
			t.Errorf("request = %s %s %v %q", r.Method, r.URL, r.Header, body)
		}
		w.WriteHeader(http.StatusPreconditionFailed)
	}}
	request := Request{Method: "PUT", Path: "/cookies", Body: []byte("jar"), Header: map[string]string{"If-Match": `"x"`}, Timeout: time.Second, MaxBytes: 100}

	good := helper(" http://100.100.1.2:20129 ", token)
	good.HTTP = web.HTTP()
	if response, err := good.Do(t.Context(), request); err != nil || response.Status != 412 {
		t.Errorf("Do() = %v, %v; the caller must see a 4xx answer", response, err)
	}
	for _, address := range []string{
		"https://100.100.1.2:20129", "http://100.100.1.2", "http://100.100.1.2:80", "http://100.128.0.1:20129", "http://100.63.0.1:20129",
		"http://192.168.1.2:20129", "http://helper.example:20129", "http://user@100.100.1.2:20129", "http://100.100.1.2:20129/path", "http://100.100.1.2:20129/?q=1",
	} {
		bad := helper(address, token)
		bad.HTTP = web.HTTP()
		if _, err := bad.Do(t.Context(), request); err == nil || strings.Contains(err.Error(), token) {
			t.Errorf("%s gave %v, want an error without the token", address, err)
		}
	}
	short := helper("http://100.100.1.2:20129", "short")
	short.HTTP = web.HTTP()
	if _, err := short.Do(t.Context(), request); err == nil {
		t.Error("a short token was accepted")
	}
	if requests != 1 {
		t.Errorf("the helper got %d requests, want 1", requests)
	}
}

func TestGet(t *testing.T) {
	status := 200
	one := helper("http://100.64.0.1:20129", token)
	one.HTTP = fakeweb.Web{"100.64.0.1:20129": func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "twelve bytes")
	}}.HTTP()
	if body, err := one.Get(t.Context(), "/lyrics", time.Second, 12); err != nil || string(body) != "twelve bytes" {
		t.Errorf("Get() = %q, %v", body, err)
	}
	if _, err := one.Get(t.Context(), "/lyrics", time.Second, 11); err == nil {
		t.Error("an answer over the limit was accepted")
	}
	for _, status = range []int{204, 302, 404, 500} {
		if _, err := one.Get(t.Context(), "/lyrics", time.Second, 100); err == nil {
			t.Errorf("status %d was accepted", status)
		}
	}
}

func TestConfigured(t *testing.T) {
	if helper(" ", token).Configured() || !helper("http://100.64.0.1:20129", "").Configured() {
		t.Error("only the address decides whether a helper is configured")
	}
}

func TestUsesTheUserspaceProxyOnHeroku(t *testing.T) {
	for key, want := range map[string]string{"": "", "tskey-fixture": "http://127.0.0.1:1056"} {
		one := New(func(name string) string { return map[string]string{"TAILSCALE_AUTHKEY": key}[name] })
		request, _ := http.NewRequest("GET", "http://100.64.0.1:20129/", nil)
		got := ""
		if choose := one.HTTP.Transport.(*http.Transport).Proxy; choose != nil {
			proxy, _ := choose(request)
			got = proxy.String()
		}
		if got != want {
			t.Errorf("with key %q the proxy is %q, want %q", key, got, want)
		}
	}
}
