// Package clientip finds out who sent a request behind Cloudflare and Heroku.
package clientip

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Published at https://www.cloudflare.com/ips/ (checked 2026-12-08).
var cloudflare = []netip.Prefix{
	netip.MustParsePrefix("173.245.48.0/20"), netip.MustParsePrefix("103.21.244.0/22"),
	netip.MustParsePrefix("103.22.200.0/22"), netip.MustParsePrefix("103.31.4.0/22"),
	netip.MustParsePrefix("141.101.64.0/18"), netip.MustParsePrefix("108.162.192.0/18"),
	netip.MustParsePrefix("190.93.240.0/20"), netip.MustParsePrefix("188.114.96.0/20"),
	netip.MustParsePrefix("197.234.240.0/22"), netip.MustParsePrefix("198.41.128.0/17"),
	netip.MustParsePrefix("162.158.0.0/15"), netip.MustParsePrefix("104.16.0.0/13"),
	netip.MustParsePrefix("104.24.0.0/14"), netip.MustParsePrefix("172.64.0.0/13"),
	netip.MustParsePrefix("131.0.72.0/22"),
	netip.MustParsePrefix("2400:cb00::/32"), netip.MustParsePrefix("2606:4700::/32"),
	netip.MustParsePrefix("2803:f800::/32"), netip.MustParsePrefix("2405:b500::/32"),
	netip.MustParsePrefix("2405:8100::/32"), netip.MustParsePrefix("2a06:98c0::/29"),
	netip.MustParsePrefix("2c0f:f248::/32"),
}

func IsCloudflare(address string) bool {
	parsed, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	parsed = parsed.Unmap()
	for _, network := range cloudflare {
		if network.Contains(parsed) {
			return true
		}
	}
	return false
}

// Resolver is the number of proxies in front of this server that append the
// address of whoever connected to them to X-Forwarded-For.
type Resolver int

// Peer is the address that connected to the outermost trusted proxy: a
// Cloudflare edge, or the real client when it skipped Cloudflare. Whatever a
// client writes into the header itself comes before that and is ignored.
func (hops Resolver) Peer(r *http.Request) string {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	forwarded := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
	for range hops {
		if strings.TrimSpace(forwarded) == "" {
			break
		}
		separator := strings.LastIndexByte(forwarded, ',')
		peer = strings.TrimSpace(forwarded[separator+1:])
		forwarded = forwarded[:max(separator, 0)]
	}
	return peer
}

// Of is the client's address. CF-Connecting-IP is only believed when a
// Cloudflare edge sent it, so a direct request cannot choose its own address.
func (hops Resolver) Of(r *http.Request) string {
	peer := hops.Peer(r)
	if IsCloudflare(peer) {
		connecting := strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))
		if _, err := netip.ParseAddr(connecting); err == nil {
			return connecting
		}
	}
	return peer
}

// RateKey identifies a client for rate limits. IPv6 clients usually own a
// whole network, so they are grouped by /56.
func (hops Resolver) RateKey(r *http.Request) string {
	address, err := netip.ParseAddr(hops.Of(r))
	if err != nil {
		return hops.Of(r)
	}
	if address = address.Unmap().WithZone(""); address.Is6() {
		network, _ := address.Prefix(56)
		return network.String()
	}
	return address.String()
}
