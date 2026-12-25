package quote

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/color.json holds the colours that the Node version picks.
func TestColorsLikeNode(t *testing.T) {
	data, err := os.ReadFile("testdata/color.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Background, Center, Edge string
		Light                    bool
		Alpha                    float64
		Names, Accents           []string
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		background := parseTone(c.Background)
		if background.light() != c.Light {
			t.Errorf("%s: light %v, want %v", c.Background, background.light(), c.Light)
		}
		if center, edge, alpha := wallpaper(background); center.String() != c.Center || edge.String() != c.Edge || alpha != c.Alpha {
			t.Errorf("%s: wallpaper %v to %v at %v, want %s to %s at %v", c.Background, center, edge, alpha, c.Center, c.Edge, c.Alpha)
		}
		for i, tone := range nameTones(background) {
			if got := tone.readableOn(background.shade(0.55)).String(); got != c.Names[i] {
				t.Errorf("%s: name %d is %s, want %s", c.Background, i, got, c.Names[i])
			}
			if got := tone.shade(0.25).String(); got != c.Accents[i] {
				t.Errorf("%s: accent %d is %s, want %s", c.Background, i, got, c.Accents[i])
			}
		}
	}
}
