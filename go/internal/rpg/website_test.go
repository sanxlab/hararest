package rpg

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/web"
)

var modified = time.Date(2026, 12, 23, 6, 36, 50, 0, time.UTC)

// example is a small website in a directory of its own.
func example(t *testing.T) http.Handler {
	t.Helper()
	parent := t.TempDir()
	for name, content := range map[string]string{
		"package.json": "{}", // Next to the website, so it must stay private.

		"rpg/index.html": "<p>page</p>", "rpg/game.js": "play()", "rpg/style.css": "p{}", "rpg/font.bin": "\x00\x01", "rpg/.env": "private",
		"rpg/.git/config": "private", "rpg/assets/index.json": "{}", "rpg/assets/README.md": "# Art", "rpg/assets/v1/one.webp": "RIFF one",
		"rpg/assets/v12/two.webp": "RIFF two", "rpg/assets/v0/old.webp": "RIFF old", "rpg/assets/new/v1/x.webp": "RIFF x",
	} {
		file := filepath.Join(parent, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	return web.NewServer(Group(Options{Assets: filepath.Join(parent, "rpg")}))
}

const immutable = "public, max-age=31536000, immutable"

func TestServesTheWebsite(t *testing.T) {
	site := example(t)
	for _, tt := range []struct{ target, kind, caching, body string }{
		{"/rpg", "text/html; charset=utf-8", "no-store", "<p>page</p>"},
		{"/rpg/?ticket=1", "text/html; charset=utf-8", "no-store", "<p>page</p>"},
		{"/rpg/index.html", "text/html; charset=utf-8", "no-store", "<p>page</p>"},
		{"/RPG/game.js", "text/javascript; charset=utf-8", "no-store", "play()"},
		{"/rpg//style.css", "text/css; charset=utf-8", "no-store", "p{}"},
		{"/rpg/font.bin", "application/octet-stream", "no-store", "\x00\x01"},
		{"/rpg/assets/index.json", "application/json; charset=utf-8", "no-store", "{}"},
		{"/rpg/assets%2F./README.md", "text/markdown; charset=utf-8", "no-store", "# Art"},
		{"/rpg/assets/v1/one.webp", "image/webp", immutable, "RIFF one"},
		{"/rpg/assets/v12/two.webp", "image/webp", immutable, "RIFF two"},
		{"/rpg/assets/v0/old.webp", "image/webp", "no-store", "RIFF old"},
		{"/rpg/assets/new/v1/x.webp", "image/webp", "no-store", "RIFF x"},
	} {
		response := send(site, "GET", tt.target, "")
		header := response.Header()
		if response.Code != 200 || response.Body.String() != tt.body || header.Get("Content-Type") != tt.kind || header.Get("Cache-Control") != tt.caching {
			t.Errorf("%s gave %d %q with %v", tt.target, response.Code, response.Body, header)
		}
		if header.Get("Last-Modified") != "Wed, 23 Dec 2026 06:36:50 GMT" || header.Get("Referrer-Policy") != "no-referrer" || header.Get("Content-Security-Policy") !=
			"default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; "+
				"base-uri 'none'; form-action 'none'; frame-ancestors 'none'" {
			t.Errorf("%s has the headers %v", tt.target, header)
		}
		if head := send(site, "HEAD", tt.target, ""); head.Code != 200 || head.Body.Len() != 0 {
			t.Errorf("HEAD %s gave %d %q", tt.target, head.Code, head.Body)
		}
	}
}

func TestHidesEverythingElse(t *testing.T) {
	site := example(t)
	for _, endpoint := range []string{
		"GET /rpg/nothing", "GET /rpg/Game.js", "GET /rpg/game.js/", "GET /rpg/game.js/x", "GET /rpg/game.js%00", "GET /rpg/%ff",
		"GET /rpg/assets", "GET /rpg/assets/", "GET /rpg/assets/v1/", "GET /rpg/apix",
		"GET /rpg/.env", "GET /rpg/%2eenv", "GET /rpg/.git/config", "GET /rpg/assets/../.env",
		"GET /rpg/../package.json", "GET /rpg/%2e%2e/package.json", "GET /rpg/..%2Fpackage.json", "GET /rpg/assets/../../package.json",
		"GET /rpg/../rpg/game.js", "GET /rpg//package.json",
		"POST /rpg/", "POST /rpg/game.js", "DELETE /rpg/assets/v1/one.webp",
	} {
		method, target, _ := strings.Cut(endpoint, " ")
		response := send(site, method, target, "")
		if response.Code != 404 || response.Body.String() != `{"status":"fail","message":"Can't find `+target+` on this server!"}` ||
			response.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s gave %d %s with %v", endpoint, response.Code, response.Body, response.Header())
		}
	}
}

func TestPartsAndRepeatedVisits(t *testing.T) {
	site := example(t)
	part := send(site, "GET", "/rpg/assets/v1/one.webp", "", "Range", "bytes=5-")
	if part.Code != 206 || part.Body.String() != "one" || part.Header().Get("Content-Range") != "bytes 5-7/8" {
		t.Errorf("a part gave %d %q with %v", part.Code, part.Body, part.Header())
	}
	known := send(site, "GET", "/rpg/assets/v1/one.webp", "", "If-Modified-Since", "Wed, 23 Dec 2026 06:36:50 GMT")
	if known.Code != 304 || known.Body.Len() != 0 || known.Header().Get("Cache-Control") != immutable {
		t.Errorf("a known file gave %d %q with %v", known.Code, known.Body, known.Header())
	}
}

// The website lives next to this module in the repository.
const realWebsite = "../../../public/rpg"

func TestRealWebsite(t *testing.T) {
	if _, err := os.Stat(realWebsite); err != nil {
		t.Skip("the website is not next to this module")
	}
	site := web.NewServer(Group(Options{Assets: realWebsite}))
	page, script := send(site, "GET", "/rpg/", "").Body.String(), send(site, "GET", "/rpg/game.js", "").Body.String()
	if !strings.Contains(page, `id="login-screen"`) || strings.Contains(page, "catalog.js") {
		t.Error("the page is not the live client")
	}
	if script == "" || strings.Contains(script, "localStorage") || strings.Contains(script, "Math.random") {
		t.Error("the script must keep its state in the bot and leave chance to it")
	}
	for _, art := range []string{"v1/char_001.webp", "v2/char_060.webp"} {
		if response := send(site, "GET", "/rpg/assets/"+art, ""); response.Code != 200 || response.Header().Get("Cache-Control") != immutable {
			t.Errorf("%s gave %d with %v", art, response.Code, response.Header())
		}
	}
	var index struct{ Characters, Enemies, Arenas map[string]string }
	if err := json.Unmarshal(send(site, "GET", "/rpg/assets/index.json", "").Body.Bytes(), &index); err != nil {
		t.Fatal(err)
	}
	if len(index.Characters) != 60 || len(index.Enemies) != 100 || len(index.Arenas) != 10 {
		t.Errorf("artwork for %d characters, %d enemies and %d arenas", len(index.Characters), len(index.Enemies), len(index.Arenas))
	}
}
