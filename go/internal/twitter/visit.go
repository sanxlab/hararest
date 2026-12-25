package twitter

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

var landing = &url.URL{Scheme: "https", Host: "savetwitter.net", Path: "/en4"}

// visit is one download at SaveTwitter. Its cookies are not shared with others.
type visit struct {
	client  *netguard.Client
	cookies http.CookieJar
}

func newVisit(client *netguard.Client) *visit {
	jar, _ := cookiejar.New(nil) // Cannot fail.
	return &visit{client: client, cookies: jar}
}

// request opens a page, or sends form when there is one. Every address is
// checked before cookies or a form go there.
func (v *visit) request(ctx context.Context, target *url.URL, form string) ([]byte, error) {
	request := netguard.Request{Timeout: 30 * time.Second, Header: map[string]string{
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/137.0.0.0 Safari/537.36",
		"Accept":     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
	}}
	if form != "" {
		request.Method, request.Body, request.Timeout = http.MethodPost, []byte(form), 45*time.Second
		maps.Copy(request.Header, map[string]string{
			"Origin": "https://savetwitter.net", "Referer": landing.String(),
			"Content-Type": "application/x-www-form-urlencoded", "X-Requested-With": "XMLHttpRequest",
		})
	}
	if len(form) > 16<<10 {
		return nil, errUnreachable
	}
	for range 4 {
		if !isProvider(target) {
			return nil, apperr.New(502, "SaveTwitter returned an invalid endpoint.")
		}
		request.URL, request.Header["Cookie"] = target.String(), v.cookieHeader(target)
		response, err := v.client.Do(ctx, request)
		if err == nil {
			v.keepCookies(target, response.Header)
			return response.Body, nil
		}
		redirect, _ := errors.AsType[*netguard.StatusError](err)
		if redirect == nil || !slices.Contains([]int{301, 302, 303, 307, 308}, redirect.Status) {
			return nil, errUnreachable
		}
		v.keepCookies(target, redirect.Header)
		// A redirected form is not a search result; never send it again.
		location := redirect.Header.Get("Location")
		if form != "" || location == "" {
			return nil, apperr.New(502, "SaveTwitter returned an unexpected redirect.")
		}
		if target, err = resolve(target, location); err != nil {
			return nil, errUnreachable
		}
	}
	return nil, apperr.New(502, "Too many SaveTwitter redirects.")
}

func (v *visit) cookieHeader(target *url.URL) string {
	var cookies []string
	for _, cookie := range v.cookies.Cookies(target) {
		cookies = append(cookies, cookie.String())
	}
	return strings.Join(cookies, "; ")
}

func (v *visit) keepCookies(target *url.URL, header http.Header) {
	v.cookies.SetCookies(target, (&http.Response{Header: header}).Cookies())
}

// resolve reads an address that SaveTwitter gave, which can be relative to base.
func resolve(base *url.URL, address string) (*url.URL, error) {
	link, err := base.Parse(address)
	if err != nil {
		return nil, err
	}
	return netguard.ParseURL(link.String())
}

func isProvider(address *url.URL) bool {
	return address.Scheme == landing.Scheme && address.Host == landing.Host && address.User == nil
}
