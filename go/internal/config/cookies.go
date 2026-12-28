package config

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const MaxCookieFileBytes = 48 << 10

// IsNetscapeCookieFile accepts only a cookie export with complete rows.
func IsNetscapeCookieFile(jar []byte) bool {
	if len(jar) == 0 || len(jar) > MaxCookieFileBytes || !utf8.Valid(jar) || !cookieFileHeader.Match(jar) {
		return false
	}
	rows := 0
	for line := range strings.Lines(string(jar)) {
		line = strings.TrimRight(line, "\r\n")
		if strings.ContainsRune(line, 0) {
			return false
		}
		if strings.TrimSpace(line) == "" || (strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "#HttpOnly_")) {
			continue
		}
		if strings.Count(line, "\t") != 6 {
			return false
		}
		rows++
	}
	return rows > 0
}

var youtubeDomain = regexp.MustCompile(`(?:^|\.)youtube\.com$`)

// HasYouTubeLogin reports whether the jar still holds an unexpired YouTube
// login. A jar that YouTube logged out must never overwrite the good copy on
// the home server. Such a jar still has __Secure-3PAPISID but no LOGIN_INFO;
// yt-dlp looks for both too.
func HasYouTubeLogin(jar []byte, now time.Time) bool {
	valid := map[string]bool{}
	for line := range strings.Lines(string(jar)) {
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "#HttpOnly_") {
			continue
		}
		fields := strings.Split(strings.TrimPrefix(line, "#HttpOnly_"), "\t")
		if len(fields) != 7 || !youtubeDomain.MatchString(fields[0]) || fields[6] == "" {
			continue
		}
		if expires, err := strconv.ParseFloat(fields[4], 64); err == nil && (expires == 0 || expires > float64(now.Unix())) {
			valid[fields[5]] = true
		}
	}
	return valid["LOGIN_INFO"] && valid["__Secure-3PAPISID"]
}

// privateCookiePath names a cookie file in a new private directory.
func privateCookiePath() (string, error) {
	directory, err := os.MkdirTemp("", "hararest-cookies-")
	if err != nil {
		return "", errors.New("unable to prepare the runtime YouTube cookie file")
	}
	return filepath.Join(directory, "yt-dlp.txt"), nil
}

// restoreCookieFile writes a private, writable cookie jar on every boot. The
// jar never appears in errors, logs or the container image.
func restoreCookieFile(encoded string) (string, error) {
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, encoded)
	jar, err := base64.StdEncoding.Strict().DecodeString(compact)
	if err != nil || len(compact) > 65536 || !IsNetscapeCookieFile(jar) {
		return "", errors.New("YTDLP_COOKIES_BASE64 must contain a base64-encoded Netscape cookie file")
	}
	file, err := privateCookiePath()
	if err != nil {
		return "", err
	}
	if os.WriteFile(file, jar, 0o600) != nil {
		_ = os.RemoveAll(filepath.Dir(file))
		return "", errors.New("unable to prepare the runtime YouTube cookie file")
	}
	return file, nil
}
