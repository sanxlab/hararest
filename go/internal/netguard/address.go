// Package netguard makes outgoing requests that cannot reach private networks.
package netguard

import (
	"cmp"
	"context"
	"errors"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

// ErrRestricted means a host resolves to an address that is not on the public
// internet.
var ErrRestricted = errors.New("target resolves to a restricted IP address")

// Only native global unicast addresses are eligible. This also excludes
// site-local, scoped and NAT64 addresses, which can reach another IPv4
// destination through a local translation gateway.
var globalIPv6 = netip.MustParsePrefix("2000::/3")

var restricted = prefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24",
	"203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
	"2001::/32", // Teredo tunnels can carry otherwise restricted IPv4 targets.
	"2001:2::/48", "2001:10::/28", "2001:20::/28", "2001:db8::/32",
	"2002::/16", // 6to4 embeds the IPv4 destination in its prefix.
	"3ffe::/16", "3fff::/20",
)

func prefixes(ranges ...string) []netip.Prefix {
	parsed := make([]netip.Prefix, len(ranges))
	for i, value := range ranges {
		parsed[i] = netip.MustParsePrefix(value)
	}
	return parsed
}

// Safe reports whether address is on the public internet.
func Safe(address netip.Addr) bool {
	if !address.IsValid() || address.Zone() != "" {
		return false
	}
	address = address.Unmap()
	if address.Is6() && !globalIPv6.Contains(address) {
		return false
	}
	return !slices.ContainsFunc(restricted, func(network netip.Prefix) bool { return network.Contains(address) })
}

// ParseURL reads an absolute URL the way browsers do: surrounding blanks do
// not count, characters that HTTP cannot carry in a query are escaped, and web
// addresses get a lower-case host without its default port, a path without dot
// segments, and no empty credentials.
func ParseURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimFunc(raw, func(r rune) bool { return r <= ' ' }))
	if err != nil || parsed.Scheme == "" {
		return nil, apperr.New(400, "Invalid URL format")
	}
	parsed.RawQuery = escapeQuery(parsed.RawQuery)
	if port, web := map[string]string{"http": ":80", "https": ":443"}[parsed.Scheme]; web {
		parsed = parsed.ResolveReference(parsed)
		parsed.Host = strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(parsed.Host), port), ":")
		if password, _ := parsed.User.Password(); parsed.User.Username() == "" && password == "" {
			parsed.User = nil
		}
		parsed.Path = cmp.Or(parsed.Path, "/")
	}
	return parsed, nil
}

func escapeQuery(query string) string {
	const hex = "0123456789ABCDEF"
	var escaped strings.Builder
	for i := range len(query) {
		switch char := query[i]; {
		case char <= ' ' || char >= 0x7f || strings.IndexByte(`"'<>`, char) >= 0:
			escaped.Write([]byte{'%', hex[char>>4], hex[char&15]})
		default:
			escaped.WriteByte(char)
		}
	}
	return escaped.String()
}

// AllowedHost reports whether host is one of hosts or a subdomain of one.
func AllowedHost(host string, hosts []string) bool {
	host = strings.ToLower(host)
	return slices.ContainsFunc(hosts, func(allowed string) bool {
		return host == allowed || strings.HasSuffix(host, "."+allowed)
	})
}

// AssertPublic checks that raw is an ordinary web address on the public
// internet and, unless hosts is nil, on one of hosts or their subdomains.
func (c *Client) AssertPublic(ctx context.Context, raw string, hosts []string) (*url.URL, error) {
	parsed, err := ParseURL(raw)
	if err != nil {
		return nil, err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, apperr.New(400, "Invalid URL protocol. Only HTTP and HTTPS are allowed.")
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return nil, apperr.New(400, "Invalid URL format")
	}
	defaultPort := map[string]string{"http": "80", "https": "443"}[parsed.Scheme]
	password, _ := parsed.User.Password()
	if parsed.User.Username() != "" || password != "" || (parsed.Port() != "" && parsed.Port() != defaultPort) {
		return nil, apperr.New(400, "URL credentials and non-standard ports are not allowed.")
	}
	if hosts != nil && !AllowedHost(host, hosts) {
		return nil, apperr.Newf(403, "Domain %s is not allowed.", host)
	}
	if _, err := c.addresses(ctx, host); errors.Is(err, ErrRestricted) {
		return nil, apperr.New(403, "Target URL resolves to a private or restricted IP address.")
	} else if err != nil {
		return nil, apperr.Newf(400, "DNS resolution failed for domain: %s", host)
	}
	return parsed, nil
}

// addresses resolves host. One restricted answer spoils all of them.
func (c *Client) addresses(ctx context.Context, host string) ([]netip.Addr, error) {
	found := []netip.Addr{}
	if literal, err := netip.ParseAddr(host); err == nil {
		found = append(found, literal)
	} else if found, err = c.Lookup(ctx, host); err != nil {
		return nil, err
	}
	if len(found) == 0 || slices.ContainsFunc(found, func(address netip.Addr) bool { return !Safe(address) }) {
		return nil, ErrRestricted
	}
	return found, nil
}
