package clientip

import (
	"net/http/httptest"
	"testing"
)

func TestIsCloudflare(t *testing.T) {
	for address, want := range map[string]bool{
		"173.245.48.1": true, "104.21.71.245": true, "2606:4700::6810:1": true, "::ffff:172.67.172.102": true,
		"8.8.8.8": false, "2001:4860::8888": false, "not-an-ip": false, "": false,
	} {
		if got := IsCloudflare(address); got != want {
			t.Errorf("IsCloudflare(%q) = %v, want %v", address, got, want)
		}
	}
}

// Heroku's router appends the address that connected to it, so with one
// trusted hop the peer is that address: a Cloudflare edge, or a direct client.
func TestOf(t *testing.T) {
	for name, tt := range map[string]struct {
		hops               int
		forwarded, connect string
		want               string
	}{
		"through Cloudflare":                    {1, "198.51.100.7, 172.64.1.2", "198.51.100.7", "198.51.100.7"},
		"direct with a forged header":           {1, "8.8.4.4", "198.51.100.7", "8.8.4.4"},
		"direct with a forged Cloudflare hop":   {1, "172.64.1.2, 8.8.4.4", "198.51.100.7", "8.8.4.4"},
		"Cloudflare without a usable header":    {1, "198.51.100.7, 172.64.1.2", "not-an-ip", "172.64.1.2"},
		"no trusted proxy ignores the headers":  {0, "1.1.1.1", "1.1.1.1", "192.0.2.1"},
		"fewer hops than trusted":               {3, "1.1.1.1", "", "1.1.1.1"},
		"no forwarded header with trusted hops": {1, "", "", "192.0.2.1"},
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest("GET", "/", nil) // Comes from 192.0.2.1.
			if tt.forwarded != "" {
				request.Header.Set("X-Forwarded-For", tt.forwarded)
			}
			request.Header.Set("CF-Connecting-IP", tt.connect)
			if got := Resolver(tt.hops).Of(request); got != tt.want {
				t.Errorf("Of() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRateKeyGroupsIPv6Networks(t *testing.T) {
	key := func(client string) string {
		request := httptest.NewRequest("GET", "/", nil)
		request.Header.Set("X-Forwarded-For", client)
		return Resolver(1).RateKey(request)
	}
	if key("2001:db8:0:1100::1") != key("2001:db8:0:11ff::2") {
		t.Error("one IPv6 /56 must share a key")
	}
	if key("2001:db8:0:1100::1") == key("2001:db8:0:1200::1") {
		t.Error("another IPv6 /56 needs its own key")
	}
	if key("8.8.8.8") != "8.8.8.8" || key("::ffff:8.8.8.8") != "8.8.8.8" {
		t.Error("an IPv4 client is keyed by its address")
	}
}
