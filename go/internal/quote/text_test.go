//go:build cgo

package quote

import (
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sanxlab/hararest/go/internal/emoji"
)

var (
	emojis *emoji.Set
	assets string // A directory like that of the deployment image.
)

func TestMain(m *testing.M) {
	directory, err := os.MkdirTemp("", "quote")
	if err != nil {
		panic(err)
	}
	assets = directory
	path := filepath.Join(assets, "emojis.zip")
	const vendored = "../../../vendor/quote-api/assets/"
	if err := emoji.Pack(path, vendored+"emoji/emoji-apple-image.json.gz", vendored+"emoji/emoji-modern-image.json.gz"); err != nil {
		panic(err)
	}
	pattern, err := os.ReadFile(vendored + "pattern_02.png")
	if err != nil {
		panic(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "pattern.png"), pattern, 0o600); err != nil {
		panic(err)
	}
	if emojis, err = emoji.Open(path); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(directory)
	os.Exit(code)
}

// needsFonts skips a test on a computer without the fonts of the deployment
// image: every text has another size there.
func needsFonts(t *testing.T) {
	t.Helper()
	for pattern, want := range map[string]string{
		"Noto Sans": "Noto Sans", "sans-serif:lang=ja": "Noto Sans CJK JP", "emoji": "Noto Color Emoji", "Noto Sans Mono,DejaVu Sans Mono": "DejaVu Sans Mono",
	} {
		got, err := exec.Command("fc-match", "--format", "%{family}", pattern).Output()
		if err != nil || !slices.Contains(strings.Split(string(got), ","), want) {
			t.Skipf("the font for %s is %q (%v), not %s", pattern, got, err, want)
		}
	}
}

// testdata/text.json is how the Node version cut, measured and laid out the
// same texts.
func TestTextLikeNode(t *testing.T) {
	needsFonts(t)
	data, err := os.ReadFile("testdata/text.json")
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		Metrics map[string]struct{ Ascent, Descent float64 }
		Cases   []struct {
			Text                                     string
			Entities                                 []entity
			Size, MaxWidth, MaxHeight, Width, Height float64
			Truncated                                bool
			Segments                                 [][]any
			Lines                                    []struct {
				Y        float64
				RTL, Cut bool
				Segments [][]float64
			}
		}
	}
	if err := json.Unmarshal(data, &recorded); err != nil {
		t.Fatal(err)
	}
	sketch := newSketch(emojis)
	defer sketch.Close()
	near := func(got, want float64) bool { return math.Abs(got-want) <= max(1, want/100) }

	for _, c := range recorded.Cases {
		name := strings.Join(strings.Fields(c.Text), " ")
		t.Run(name[:min(len(name), 40)], func(t *testing.T) {
			text := sketch.cut(c.Text, c.Entities, c.Size)
			var got, want []string
			for _, piece := range text.pieces {
				got = append(got, piece.text)
			}
			for _, segment := range c.Segments {
				want = append(want, segment[1].(string))
			}
			if strings.Join(got, "|") != strings.Join(want, "|") {
				t.Fatalf("pieces\n%q, want\n%q", got, want)
			}
			for i, piece := range text.pieces {
				if width := c.Segments[i][3].(float64); !near(piece.width, width) {
					t.Errorf("%q is %.2f wide, want %.2f", piece.text, piece.width, width)
				}
			}
			layout := text.fit(c.MaxWidth, c.MaxHeight)
			if !near(layout.width, c.Width) || !near(layout.height, c.Height) || layout.truncated != c.Truncated || len(layout.lines) != len(c.Lines) {
				t.Fatalf("%.2f × %.2f in %d lines, truncated %v; want %.2f × %.2f in %d lines, truncated %v",
					layout.width, layout.height, len(layout.lines), layout.truncated, c.Width, c.Height, len(c.Lines), c.Truncated)
			}
			for i, line := range layout.lines {
				want := c.Lines[i]
				if !near(line.y, want.Y) || line.rtl != want.RTL || line.cut != want.Cut || len(line.spans) != len(want.Segments) {
					t.Fatalf("line %d: y %.2f, rtl %v, cut %v, %d spans; want %+v", i, line.y, line.rtl, line.cut, len(line.spans), want)
				}
				for j, span := range line.spans {
					want := want.Segments[j]
					if span.piece != int(want[0]) || !near(span.x, want[1]) || span.from != int(want[2]) || span.to != int(want[3]) {
						t.Errorf("line %d, span %d: %+v, want %v", i, j, span, want)
					}
				}
			}
		})
	}
	for size, want := range recorded.Metrics {
		var value float64
		json.Unmarshal([]byte(size), &value)
		if ascent, descent := sketch.lineBox(value); ascent != want.Ascent || descent != want.Descent {
			t.Errorf("line box at %s px: %v and %v, want %v and %v", size, ascent, descent, want.Ascent, want.Descent)
		}
	}
}
