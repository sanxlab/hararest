package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

const cookie = "# Netscape HTTP Cookie File\n#HttpOnly_.youtube.com\tTRUE\t/\tTRUE\t2147483647\tSID\tfixture-secret\n"

func load(values map[string]string) (Config, error) {
	return Load(func(name string) string { return values[name] })
}

func TestDefaults(t *testing.T) {
	config, err := load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if config.Port != 1337 || config.TrustProxyHops != 0 || config.Environment != "development" || config.ScraperConcurrency != 2 ||
		config.RequireCloudflare || len(config.APIKeys) != 0 {
		t.Errorf("defaults = %+v", config)
	}
	if yt := config.YouTube; yt.Concurrency != 4 || yt.StallRestartAfter != 3 || yt.Path != "./bin/yt-dlp" ||
		yt.CookiePath != "./cookies.txt" || yt.TmpDir != "./tmp" || yt.POTProviderURL != "" {
		t.Errorf("YouTube defaults = %+v", yt)
	}
}

func TestReadsValues(t *testing.T) {
	first, second := strings.Repeat("k", 40), strings.Repeat("n", 48)
	config, err := load(map[string]string{
		"PORT": "8080", "TRUST_PROXY_HOPS": "1", "NODE_ENV": "production", "API_KEYS": " " + first + " , " + second + " ,",
		"REQUIRE_CLOUDFLARE": " TRUE ", "CLOUDFLARE_ORIGIN_SECRET": first, "PLAYER_PUBLIC_URL": " https://api.example.com ",
		"RPG_UPSTREAM_URL": "http://bot.example:9000", "RPG_GATEWAY_SECRET": second, "CAI_TOKEN": " token ",
		"YTDLP_STALL_RESTART_AFTER": "0", "YTDLP_POT_PROVIDER_URL": "http://127.0.0.1:4416/pot",
	})
	if err != nil {
		t.Fatal(err)
	}
	if config.Port != 8080 || config.TrustProxyHops != 1 || !config.Production() || strings.Join(config.APIKeys, " ") != first+" "+second ||
		!config.RequireCloudflare || config.OriginSecrets[0] != first || config.PlayerPublicURL != "https://api.example.com" ||
		config.RPGUpstreamURL != "http://bot.example:9000" || config.RPGGatewaySecret != second || config.CAIToken != "token" ||
		config.YouTube.StallRestartAfter != 0 || config.YouTube.POTProviderURL != "http://127.0.0.1:4416/pot" {
		t.Error("a value was not read as configured")
	}
}

func TestRefusesInvalidValuesWithoutRepeatingThem(t *testing.T) {
	for name, tt := range map[string]map[string]string{
		"API_KEYS":                  {"NODE_ENV": "production"},
		"API_KEYS ":                 {"NODE_ENV": "production", "API_KEYS": ", ,"},
		"API_KEYS  ":                {"API_KEYS": "hunter2-short"},
		"API_KEYS   ":               {"API_KEYS": "hunter2-with a blank " + strings.Repeat("x", 30)},
		"CLOUDFLARE_ORIGIN_SECRET":  {"CLOUDFLARE_ORIGIN_SECRET": "hunter2-short"},
		"RPG_GATEWAY_SECRET":        {"RPG_GATEWAY_SECRET": "hunter2-short"},
		"PORT":                      {"PORT": "hunter2"},
		"PORT ":                     {"PORT": "70000"},
		"TRUST_PROXY_HOPS":          {"TRUST_PROXY_HOPS": "6"},
		"NODE_ENV":                  {"NODE_ENV": "hunter2"},
		"SCRAPER_CONCURRENCY":       {"SCRAPER_CONCURRENCY": "0"},
		"YTDLP_CONCURRENCY":         {"YTDLP_CONCURRENCY": "1.5"},
		"YTDLP_STALL_RESTART_AFTER": {"YTDLP_STALL_RESTART_AFTER": "21"},
		"PLAYER_PUBLIC_URL":         {"PLAYER_PUBLIC_URL": "https://user:hunter2@example.com"},
		"PLAYER_PUBLIC_URL ":        {"PLAYER_PUBLIC_URL": "https://example.com/hunter2"},
		"RPG_UPSTREAM_URL":          {"RPG_UPSTREAM_URL": "ftp://hunter2.example"},
		"YTDLP_POT_PROVIDER_URL":    {"YTDLP_POT_PROVIDER_URL": "http://hunter2.example/?q=1"},
		"YTDLP_POT_PROVIDER_URL ":   {"YTDLP_POT_PROVIDER_URL": "http://hunter2.example/;x=1"},
		"YTDLP_COOKIES_BASE64":      {"YTDLP_COOKIES_BASE64": "hunter2!"},
	} {
		_, err := load(tt)
		if err == nil || !strings.Contains(err.Error(), strings.TrimSpace(name)) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: error %v must name the variable and not its value", name, err)
		}
	}
}

func TestCookiePathPriority(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte(cookie))
	for name, tt := range map[string]struct {
		values map[string]string
		want   string
	}{
		"mounted file": {map[string]string{"YTDLP_COOKIES_PATH": "/app/cookies.txt"}, `^/app/cookies\.txt$`},
		"home helper":  {map[string]string{"YTDLP_COOKIES_PATH": "/app/cookies.txt", "HOME_HELPER_URL": "http://100.64.0.1:20129"}, `/hararest-cookies-[^/]+/yt-dlp\.txt$`},
		"config value": {map[string]string{"YTDLP_COOKIES_PATH": "/app/cookies.txt", "YTDLP_COOKIES_BASE64": encoded}, `/hararest-cookies-[^/]+/yt-dlp\.txt$`},
	} {
		t.Setenv("TMPDIR", t.TempDir())
		config, err := load(tt.values)
		if err != nil || !regexp.MustCompile(tt.want).MatchString(config.YouTube.CookiePath) {
			t.Errorf("%s: cookie path = %s, %v", name, config.YouTube.CookiePath, err)
		}
	}
}

func TestRestoreCookieFile(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	windows := strings.ReplaceAll(cookie, "\n", "\r\n")
	wrapped := regexp.MustCompile(`(.{60})`).ReplaceAllString(base64.StdEncoding.EncodeToString([]byte(windows)), "$1\n")
	for encoded, want := range map[string]string{base64.StdEncoding.EncodeToString([]byte(cookie)): cookie, wrapped: windows} {
		file, err := restoreCookieFile(encoded)
		if err != nil {
			t.Fatal(err)
		}
		if content, _ := os.ReadFile(file); string(content) != want {
			t.Error("the cookie file changed on the way")
		}
		info, _ := os.Stat(file)
		directory, _ := os.Stat(filepath.Dir(file))
		if info.Mode().Perm() != 0o600 || directory.Mode().Perm() != 0o700 {
			t.Errorf("modes = %v in %v, want private ones", info.Mode(), directory.Mode())
		}
	}
	encode := func(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }
	for i, encoded := range []string{
		"fixture-secret!", encode("fixture-secret"), encode("# Netscape HTTP Cookie File\n"),
		encode("# Netscape HTTP Cookie File\nfixture-secret\n"), encode(cookie + "\x00"), encode(cookie + "\xff"), strings.Repeat("A", 65540),
	} {
		if _, err := restoreCookieFile(encoded); err == nil || err.Error() != "YTDLP_COOKIES_BASE64 must contain a base64-encoded Netscape cookie file" {
			t.Errorf("case %d gave %v", i, err)
		}
	}
}

func TestHasYouTubeLogin(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	row := func(prefix, expires, name string) string {
		return prefix + ".youtube.com\tTRUE\t/\tTRUE\t" + expires + "\t" + name + "\tsecret\n"
	}
	const later = "2147483647"
	session, account := row("#HttpOnly_", later, "LOGIN_INFO"), row("", later, "__Secure-3PAPISID")
	for name, tt := range map[string]struct {
		rows string
		want bool
	}{
		"valid":           {session + account, true},
		"HTTP only":       {session + row("#HttpOnly_", later, "__Secure-3PAPISID"), true},
		"session":         {session + row("", "0", "__Secure-3PAPISID"), true},
		"expired account": {session + row("", "1000", "__Secure-3PAPISID"), false},
		"expired session": {row("#HttpOnly_", "1000", "LOGIN_INFO") + account, false},
		"logged out":      {account + row("#HttpOnly_", later, "__Secure-3PSID"), false}, // What /logout of YouTube leaves.
		"visitor only":    {row("", later, "VISITOR_INFO1_LIVE"), false},
		"commented":       {session + "# " + account, false},
	} {
		if got := HasYouTubeLogin([]byte("# Netscape HTTP Cookie File\n"+tt.rows), now); got != tt.want {
			t.Errorf("%s: HasYouTubeLogin() = %v, want %v", name, got, tt.want)
		}
	}
}

// A value that was pasted with its line break still works, as it did with the
// Node server: a header cannot carry one.
func TestBlanksAroundValuesDoNotCount(t *testing.T) {
	clean, blank := map[string]string{
		"PLAYER_PUBLIC_URL": "https://player.example.com", "RPG_UPSTREAM_URL": "https://bot.example.com",
		"RPG_GATEWAY_SECRET": strings.Repeat("r", 32), "API_KEYS": strings.Repeat("a", 32), "CAI_TOKEN": "cai",
		"YTDLP_PATH": "/bin/yt-dlp", "TMP_DIR": "/tmp/x", "YTDLP_POT_PROVIDER_URL": "https://pot.example.com",
		"PYTHON_BIN": "/bin/python", "INSTAGRAM_FALLBACK_PYTHON_SCRIPT": "a.py", "AVSCAN_PYTHON_SCRIPT": "b.py",
		"GOOGLE_LENS_WORKER_URL": "https://lens.example.com", "GOOGLE_LENS_WORKER_TOKEN": "lens",
		"CLOUDFLARE_ACCESS_CLIENT_ID": "id", "CLOUDFLARE_ACCESS_CLIENT_SECRET": "secret", "CLOUDFLARE_ORIGIN_SECRET": strings.Repeat("o", 32),
		"GOOGLE_LENS_PYTHON": "/bin/lens", "GOOGLE_LENS_PROFILE_DIR": "/tmp/profile", "GOOGLE_LENS_CHROMIUM": "/bin/chromium",
		"BILIBILI_SESSDATA": "session", "BRAVE_SEARCH_API_KEY": "brave", "RULE34_API_URL": "https://api.example.com",
		"RULE34_USER_ID": "1", "RULE34_API_KEY": "key", "NODE_ENV": "production", "REQUIRE_CLOUDFLARE": "1", "YTDLP_COOKIES_PATH": "/tmp/cookies.txt",
	}, map[string]string{}
	for name, value := range clean {
		blank[name] = " " + value + "\r\n"
	}
	want, err := Load(func(name string) string { return clean[name] })
	if err != nil {
		t.Fatal(err)
	}
	got, err := Load(func(name string) string { return blank[name] })
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}
