package emoji

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const onePixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// pack writes a set with a picture for each code and opens it.
func pack(t *testing.T, pictures map[string]string, more ...map[string]string) *Set {
	t.Helper()
	path := filepath.Join(t.TempDir(), "emojis.zip")
	var sources []string
	for i, source := range append([]map[string]string{pictures}, more...) {
		data, err := json.Marshal(source)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, filepath.Join(t.TempDir(), string(rune('a'+i))+".json.gz"))
		var packed bytes.Buffer
		writer := gzip.NewWriter(&packed)
		writer.Write(data)
		writer.Close()
		if err := os.WriteFile(sources[i], packed.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Pack(path, sources...); err != nil {
		t.Fatal(err)
	}
	set, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { set.Close() })
	return set
}

func found(set *Set, text string) []string {
	var emojis []string
	runes := []rune(text)
	for _, match := range set.Find(runes) {
		emojis = append(emojis, string(runes[match.Start:match.End]))
	}
	return emojis
}

func TestFindTakesTheLongestEmoji(t *testing.T) {
	set := pack(t, map[string]string{
		"1f44b": onePixel, "1f469": onePixel, "1f469-1f3fd-200d-1f4bb": onePixel, "2764-fe0f": onePixel, "2764-fe0f-200d-1f525": onePixel,
		"1f525": onePixel, "1f1ee-1f1e9": onePixel, "0031-fe0f-20e3": onePixel, "00a9-fe0f": onePixel, "231a": onePixel,
	})
	for text, want := range map[string][]string{
		"Halo 👋 dunia":    {"👋"},
		"👩👩🏽‍💻":           {"👩", "👩🏽‍💻"},
		"❤️ ❤ ❤️‍🔥 ❤‍🔥":   {"❤️", "❤", "❤️‍🔥", "❤‍🔥"}, // With and without variation selectors.
		"❤️🔥":             {"❤️", "🔥"},
		"🇮🇩🇮🇩 🇮":          {"🇮🇩", "🇮🇩"},
		"1 11 1️⃣ 1⃣ 1️":  {"1️⃣", "1⃣"},
		"© 2026 ⌚️ ⌚":     {"©", "⌚️", "⌚"},
		"👩‍x":             {"👩"},
		"tanpa emoji 123": nil,
		"":                nil,
	} {
		if got := found(set, text); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: found %q, want %q", text, got, want)
		}
	}
}

func TestPackLeavesOutBrokenPictures(t *testing.T) {
	page := base64.StdEncoding.EncodeToString([]byte("<!DOCTYPE html><title>Not Found</title>"))
	set := pack(t, map[string]string{"1f44b": onePixel, "1f525": page}, map[string]string{"1f525": onePixel, "1f44b": page})
	for _, match := range set.Find([]rune("👋🔥")) {
		data, err := match.Picture()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := png.Decode(bytes.NewReader(data)); err != nil {
			t.Error(err)
		}
	}
	if got := found(set, "👋🔥"); len(got) != 2 {
		t.Errorf("found %q, want both", got)
	}
	matches := pack(t, map[string]string{"1f525": page}).Find([]rune("🔥"))
	if len(matches) != 1 {
		t.Fatal("an emoji without a picture must still be recognized")
	}
	if _, err := matches[0].Picture(); !errors.Is(err, ErrNoPicture) {
		t.Errorf("Picture of a broken picture: %v", err)
	}
}

// The pictures of the deployment, as the quote renderer of the Node version
// ships them.
func TestVendoredPictures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "emojis.zip")
	const vendored = "../../../vendor/quote-api/assets/emoji/"
	if err := Pack(path, vendored+"emoji-apple-image.json.gz", vendored+"emoji-modern-image.json.gz"); err != nil {
		t.Fatal(err)
	}
	set, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	want := []string{"😳", "🙄", "👩🏽‍💻", "🫪", "🫫", "🏴󠁧󠁢󠁥󠁮󠁧󠁿", "👨‍👩‍👧‍👦", "❤️‍🔥"}
	if got := found(set, "Mohamad Fikri 😳 🙄 👩🏽‍💻 🫪 🫫 🏴󠁧󠁢󠁥󠁮󠁧󠁿 👨‍👩‍👧‍👦 ❤️‍🔥 1 # *"); !reflect.DeepEqual(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
	pictures := 0
	for _, emoji := range set.emojis {
		if _, err := emoji.Picture(); err == nil {
			pictures++
		}
	}
	if len(set.emojis) != 3963 || pictures != 3746 {
		t.Errorf("%d emojis with %d pictures, want 3963 with 3746", len(set.emojis), pictures)
	}
}
