// Package config reads the settings of this server from its environment.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type Config struct {
	Port            int
	TrustProxyHops  int
	Environment     string // development, production or test
	PlayerPublicURL string
	// The bot's private RPG API and the secret this server shows it.
	RPGUpstreamURL   string
	RPGGatewaySecret string
	APIKeys          []string
	// Character.AI session token. Empty disables /api/cai (503).
	CAIToken string
	// How many scraper processes (AVScan, Facebook, Instagram) run at once.
	ScraperConcurrency int
	// Serve only requests that came through Cloudflare; the direct
	// herokuapp.com address then answers nothing but /health.
	RequireCloudflare bool
	// Proves a request came through our own Cloudflare zone.
	OriginSecrets []string
	YouTube       YouTube

	// Python runs the scrapers below.
	Python          string
	InstagramScript string
	AVScanScript    string
	LyricsScript    string
	Lens            Lens

	// Credentials of single providers; without one its feature is off.
	BilibiliSession string
	BraveKey        string
	Rule34          Rule34
}

// Lens says where Google Lens pages are read: on a remote worker, or with a
// local script outside production.
type Lens struct {
	WorkerURL, WorkerToken       string
	AccessID, AccessSecret       string // Cloudflare Access in front of the worker.
	Python, Script               string
	ProfileDirectory, ChromePath string
}

type Rule34 struct{ URL, UserID, Key string }

type YouTube struct {
	Concurrency int
	// Stalled downloads in a row before the process restarts; 0 disables.
	StallRestartAfter int
	Path              string
	CookiePath        string
	TmpDir            string
	POTProviderURL    string
}

func (c Config) Production() bool { return c.Environment == "production" }

// Load reads every setting through get. Its errors name the variable that is
// wrong and never its value.
func Load(get func(name string) string) (Config, error) {
	reader := reader{get: get}
	config := Config{
		Port:               reader.number("PORT", 1337, 1, 65535),
		TrustProxyHops:     reader.number("TRUST_PROXY_HOPS", 0, 0, 5),
		Environment:        reader.text("NODE_ENV", "development"),
		PlayerPublicURL:    reader.origin("PLAYER_PUBLIC_URL"),
		RPGUpstreamURL:     reader.origin("RPG_UPSTREAM_URL"),
		RPGGatewaySecret:   strings.TrimSpace(get("RPG_GATEWAY_SECRET")),
		APIKeys:            reader.secrets("API_KEYS"),
		CAIToken:           strings.TrimSpace(get("CAI_TOKEN")),
		ScraperConcurrency: reader.number("SCRAPER_CONCURRENCY", 2, 1, 8),
		RequireCloudflare:  slices.Contains([]string{"1", "true"}, strings.ToLower(strings.TrimSpace(get("REQUIRE_CLOUDFLARE")))),
		OriginSecrets:      reader.secrets("CLOUDFLARE_ORIGIN_SECRET"),
		YouTube: YouTube{
			Concurrency:       reader.number("YTDLP_CONCURRENCY", 4, 1, 8),
			StallRestartAfter: reader.number("YTDLP_STALL_RESTART_AFTER", 3, 0, 20),
			Path:              reader.text("YTDLP_PATH", "./bin/yt-dlp"),
			TmpDir:            reader.text("TMP_DIR", "./tmp"),
			POTProviderURL:    get("YTDLP_POT_PROVIDER_URL"),
		},
		Python:          reader.text("PYTHON_BIN", "python3"),
		InstagramScript: reader.text("INSTAGRAM_FALLBACK_PYTHON_SCRIPT", "src/modules/instagram/snapinsta_scraper.py"),
		AVScanScript:    reader.text("AVSCAN_PYTHON_SCRIPT", "src/modules/avscan/avscan_scraper.py"),
		LyricsScript:    "src/modules/youtube/ytmusic_lyrics.py",
		Lens: Lens{
			WorkerURL: get("GOOGLE_LENS_WORKER_URL"), WorkerToken: get("GOOGLE_LENS_WORKER_TOKEN"),
			AccessID: get("CLOUDFLARE_ACCESS_CLIENT_ID"), AccessSecret: get("CLOUDFLARE_ACCESS_CLIENT_SECRET"),
			Python:           reader.text("GOOGLE_LENS_PYTHON", "/opt/google-lens/bin/python"),
			Script:           "src/modules/google-lens/google_lens_scraper.py",
			ProfileDirectory: get("GOOGLE_LENS_PROFILE_DIR"), ChromePath: get("GOOGLE_LENS_CHROMIUM"),
		},
		BilibiliSession: strings.TrimSpace(get("BILIBILI_SESSDATA")),
		BraveKey:        get("BRAVE_SEARCH_API_KEY"),
		Rule34: Rule34{
			URL:    strings.TrimSpace(get("RULE34_API_URL")),
			UserID: strings.TrimSpace(get("RULE34_USER_ID")), Key: strings.TrimSpace(get("RULE34_API_KEY")),
		},
	}
	if !slices.Contains([]string{"development", "production", "test"}, config.Environment) {
		reader.fail("NODE_ENV must be development, production or test")
	}
	if config.Production() && len(config.APIKeys) == 0 {
		reader.fail("API_KEYS is required in production")
	}
	if secret := config.RPGGatewaySecret; secret != "" && !strong(secret) {
		reader.fail("RPG_GATEWAY_SECRET needs at least 32 characters without whitespace")
	}
	if value := config.YouTube.POTProviderURL; value != "" && (!plainURL(value) || strings.ContainsAny(value, ";, \t\r\n")) {
		reader.fail("YTDLP_POT_PROVIDER_URL must be an HTTP(S) URL without credentials, query, or fragment")
	}
	if len(reader.problems) > 0 {
		return Config{}, errors.Join(reader.problems...)
	}

	// Priority: the value itself, then a private file that the home helper
	// fills at runtime, then a mounted file.
	var err error
	if encoded := get("YTDLP_COOKIES_BASE64"); strings.TrimSpace(encoded) != "" {
		config.YouTube.CookiePath, err = restoreCookieFile(encoded)
	} else if strings.TrimSpace(get("HOME_HELPER_URL")) != "" {
		config.YouTube.CookiePath, err = privateCookiePath()
	} else {
		config.YouTube.CookiePath = reader.text("YTDLP_COOKIES_PATH", "./cookies.txt")
	}
	return config, err
}

type reader struct {
	get      func(string) string
	problems []error
}

func (r *reader) fail(format string, args ...any) {
	r.problems = append(r.problems, fmt.Errorf(format, args...))
}

func (r *reader) text(name, fallback string) string {
	if value := r.get(name); value != "" {
		return value
	}
	return fallback
}

func (r *reader) number(name string, fallback, low, high int) int {
	value := strings.TrimSpace(r.get(name))
	if value == "" {
		return fallback
	}
	number, err := strconv.Atoi(value)
	if err != nil || number < low || number > high {
		r.fail("%s must be a whole number from %d to %d", name, low, high)
	}
	return number
}

func (r *reader) origin(name string) string {
	value := strings.TrimSpace(r.get(name))
	if value == "" {
		return ""
	}
	if parsed, err := url.Parse(value); err != nil || !plainURL(value) || (parsed.Path != "" && parsed.Path != "/") {
		r.fail("%s must be an HTTP(S) origin without credentials, path, query, or fragment", name)
	}
	return value
}

func plainURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" &&
		parsed.User == nil && parsed.RawQuery == "" && !parsed.ForceQuery && !strings.Contains(value, "#")
}

// secrets reads a comma-separated list; more than one allows rotation without
// downtime.
func (r *reader) secrets(name string) []string {
	var secrets []string
	for part := range strings.SplitSeq(r.get(name), ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		if !strong(part) {
			r.fail("%s entries need at least 32 characters without whitespace", name)
		}
		secrets = append(secrets, part)
	}
	return secrets
}

func strong(secret string) bool {
	return len(secret) >= 32 && strings.IndexFunc(secret, unicode.IsSpace) < 0
}

var cookieFileHeader = regexp.MustCompile(`^# (?:Netscape )?HTTP Cookie File(?:\r?\n|$)`)
