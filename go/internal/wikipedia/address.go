package wikipedia

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

var articleHost = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.m)?\.wikipedia\.org$`)

// articleURL checks that link, found at base, leads to an article. The result
// is the address of the desktop page without query and fragment.
func articleURL(base *url.URL, link string) (*url.URL, error) {
	if end := strings.IndexAny(link, "?#"); end >= 0 {
		link = link[:end]
	}
	address, err := resolve(base, link)
	if _, broken := errors.AsType[url.EscapeError](err); broken {
		return nil, apperr.New(400, "Invalid Wikipedia article title.")
	} else if err != nil || address.Scheme == "" {
		return nil, apperr.New(400, "Invalid Wikipedia URL.")
	}
	host := address.Hostname()
	if !articleHost.MatchString(host) {
		return nil, apperr.New(403, "Only Wikipedia article URLs are allowed.")
	}
	port, isWeb := map[string]string{"https": "443", "http": "80"}[address.Scheme]
	password, _ := address.User.Password()
	if !isWeb || address.User.Username() != "" || password != "" || (address.Port() != "" && address.Port() != port) {
		return nil, apperr.New(400, "Invalid Wikipedia URL protocol, credentials, or port.")
	}
	title, found := strings.CutPrefix(address.Path, "/wiki/")
	if !utf8.ValidString(title) {
		return nil, apperr.New(400, "Invalid Wikipedia article title.")
	}
	if !found || strings.TrimFunc(title, blank) == "" {
		return nil, apperr.New(400, "URL must use the Wikipedia /wiki/Article format.")
	}
	address.Scheme, address.User = "https", nil
	address.Host = strings.Replace(host, ".m.wikipedia.org", ".wikipedia.org", 1)
	return address, nil
}

// resolve follows link from base like a browser: characters that a browser
// escapes in a path are escaped first, because net/url would then also rewrite
// others, such as the parentheses in Café_(film).
func resolve(base *url.URL, link string) (*url.URL, error) {
	var escaped strings.Builder
	for _, char := range []byte(strings.TrimSpace(link)) {
		if char <= ' ' || char >= 0x7f || strings.IndexByte("\"<>`{}", char) >= 0 {
			fmt.Fprintf(&escaped, "%%%02X", char)
		} else {
			escaped.WriteByte(char)
		}
	}
	address, err := base.Parse(escaped.String())
	if err != nil {
		return nil, err
	}
	address.Host = strings.ToLower(address.Host)
	return address, nil
}
