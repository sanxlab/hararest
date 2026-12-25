//go:build cgo

package canvas

import (
	"bytes"
	"image"
	"image/color"
	"testing"

	_ "golang.org/x/image/webp"
)

func at(t *testing.T, c *Canvas, x, y int) color.NRGBA {
	t.Helper()
	if err := c.Err(); err != nil {
		t.Fatal(err)
	}
	return c.Picture().NRGBAAt(x, y)
}

func close(a, b color.NRGBA) bool {
	near := func(a, b uint8) bool { return max(a, b)-min(a, b) <= 2 }
	return near(a.R, b.R) && near(a.G, b.G) && near(a.B, b.B) && near(a.A, b.A)
}

func TestPicturesKeepTheirColours(t *testing.T) {
	var studio Studio
	defer studio.Close()
	source := image.NewNRGBA(image.Rect(5, 5, 8, 7)) // Its bounds do not start at zero.
	source.SetNRGBA(5, 5, color.NRGBA{200, 100, 50, 255})
	source.SetNRGBA(7, 6, color.NRGBA{255, 0, 0, 128})
	c := studio.FromPicture(source, 0)
	if c.Width != 3 || c.Height != 2 {
		t.Fatalf("%d × %d, want 3 × 2", c.Width, c.Height)
	}
	if got := at(t, c, 0, 0); got != (color.NRGBA{200, 100, 50, 255}) {
		t.Errorf("opaque pixel: %v", got)
	}
	if got := at(t, c, 2, 1); got != (color.NRGBA{255, 0, 0, 128}) {
		t.Errorf("transparent pixel: %v", got)
	}
	if got := at(t, c, 1, 1); got != (color.NRGBA{}) {
		t.Errorf("empty pixel: %v", got)
	}
}

func TestLargePicturesBecomeSmaller(t *testing.T) {
	var studio Studio
	defer studio.Close()
	for _, c := range []struct{ width, height, wantWidth, wantHeight int }{
		{2000, 1000, 100, 50}, {150, 90, 100, 60}, {90, 1001, 9, 100}, {100, 100, 100, 100}, {1000, 1, 100, 1},
	} {
		source := image.NewNRGBA(image.Rect(0, 0, c.width, c.height))
		for y := range c.height {
			for x := c.width / 2; x < c.width; x++ {
				source.SetNRGBA(x, y, color.NRGBA{250, 100, 10, 255})
			}
		}
		got := studio.FromPicture(source, 100)
		if got.Width != c.wantWidth || got.Height != c.wantHeight {
			t.Errorf("%d × %d became %d × %d, want %d × %d", c.width, c.height, got.Width, got.Height, c.wantWidth, c.wantHeight)
		}
		if pixel := at(t, got, got.Width-1, got.Height-1); !close(pixel, color.NRGBA{250, 100, 10, 255}) {
			t.Errorf("%d × %d: right corner %v", c.width, c.height, pixel)
		}
		if pixel := at(t, got, 0, 0); pixel.A != 0 {
			t.Errorf("%d × %d: left corner %v", c.width, c.height, pixel)
		}
	}
}

func TestWebPIsLossless(t *testing.T) {
	picture := image.NewNRGBA(image.Rect(0, 0, 9, 5))
	for i := range picture.Pix {
		picture.Pix[i] = byte(i * 37)
		if i%4 == 3 {
			picture.Pix[i] |= 1 // Colours without opacity may change.
		}
	}
	data, err := EncodeWebP(picture)
	if err != nil {
		t.Fatal(err)
	}
	decoded, format, err := image.Decode(bytes.NewReader(data))
	if err != nil || format != "webp" {
		t.Fatal(format, err)
	}
	for y := range 5 {
		for x := range 9 {
			if got := decoded.At(x, y); got != picture.At(x, y) {
				t.Fatalf("pixel %d, %d: %v, want %v", x, y, got, picture.At(x, y))
			}
		}
	}
}

func TestResize(t *testing.T) {
	var studio Studio
	defer studio.Close()
	c := studio.New(300, 200)
	c.FillRect(Hex("#336699"), 0, 0, 150, 200)
	for scale, size := range map[float64][2]int{0.3: {90, 60}, 3: {900, 600}, 1: {300, 200}, 0.001: {1, 1}} {
		scaled := studio.Resize(c, scale)
		if scaled.Width != size[0] || scaled.Height != size[1] {
			t.Fatalf("%d × %d, want %v", scaled.Width, scaled.Height, size)
		}
		if size[0] == 1 {
			continue
		}
		if got := at(t, scaled, 0, 0); !close(got, color.NRGBA{0x33, 0x66, 0x99, 255}) {
			t.Errorf("%v: left corner %v", size, got)
		}
		if got := at(t, scaled, size[0]-1, size[1]-1); got.A != 0 {
			t.Errorf("%v: right corner %v", size, got)
		}
	}
}

// 335 × 0.3 is 100.5: the picture gets 100 rows, but its content must not
// shrink more for that. The edge at row 33 belongs to 9.65, not to 9.85.
func TestResizeKeepsTheScaleWhenTheSizeIsRounded(t *testing.T) {
	var studio Studio
	defer studio.Close()
	c := studio.New(1000, 335)
	c.FillRect(Hex("#336699"), 0, 0, 1000, 33)
	scaled := studio.Resize(c, 0.3)
	if scaled.Width != 300 || scaled.Height != 100 {
		t.Fatalf("%d × %d", scaled.Width, scaled.Height)
	}
	if alpha := at(t, scaled, 150, 9).A; alpha < 150 || alpha > 185 {
		t.Errorf("the edge has opacity %d, want about 0.65 × 255", alpha)
	}
}

func TestTooLargeCanvasIsAnError(t *testing.T) {
	var studio Studio
	defer studio.Close()
	c := studio.New(1e6, 1e6)
	c.FillRect(Color{A: 1}, 0, 0, 1, 1)
	studio.Resize(c, 0.00001)
	if c.Err() == nil {
		t.Error("a canvas of 10¹² pixels must fail")
	}
}

func TestShowKeepsTheColoursOfAFont(t *testing.T) {
	var studio Studio
	defer studio.Close()
	c := studio.New(40, 40)
	c.Show("❤️‍🔥", 0, 0, 40)
	red := 0
	for i, picture := 0, c.Picture(); i < len(picture.Pix); i += 4 {
		if pixel := picture.Pix[i:]; pixel[3] > 200 && int(pixel[0]) > int(pixel[2])+80 {
			red++
		}
	}
	if red < 200 {
		t.Errorf("%d red pixels, want a burning heart", red)
	}
}
