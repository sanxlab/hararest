package rpg

import (
	"fmt"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/sanxlab/hararest/go/internal/web"
)

// Go would take these from the system, where they may be missing or different.
var contentTypes = map[string]string{
	".css": "text/css; charset=utf-8", ".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8",
	".json": "application/json; charset=utf-8", ".md": "text/markdown; charset=utf-8", ".webp": "image/webp",
}

// New artwork gets a new directory, so what is in one never changes.
var artwork = regexp.MustCompile(`^assets/v[1-9]\d*/`)

// website answers with files from directory.
func website(directory string) web.Middleware {
	return func(next web.Handler) web.Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				return next(w, r)
			}
			name := path.Clean(strings.TrimLeft(r.URL.Path[len("/rpg"):], "/"))
			isPage := name == "."
			if isPage {
				name = "index.html"
			} else if strings.HasSuffix(r.URL.Path, "/") || strings.Contains("/"+name, "/.") { // Hidden, or outside of directory.
				return next(w, r)
			}
			file, err := os.OpenInRoot(directory, name)
			if err != nil {
				return next(w, r)
			}
			defer file.Close()
			info, err := file.Stat()
			if err != nil || info.IsDir() {
				return next(w, r)
			}
			header := w.Header()
			header.Set("Accept-Ranges", "bytes")
			if isPage {
				header.Set("ETag", fmt.Sprintf(`W/"%x-%x"`, info.Size(), info.ModTime().UnixMilli()))
			}
			if artwork.MatchString(name) {
				header.Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			if known := contentTypes[path.Ext(name)]; known != "" {
				header.Set("Content-Type", known)
			}
			http.ServeContent(w, r, name, info.ModTime(), file)
			return nil
		}
	}
}
