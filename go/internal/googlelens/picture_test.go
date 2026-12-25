package googlelens

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"slices"
	"testing"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

func pngOf(pixels image.Image) []byte {
	var file bytes.Buffer
	_ = (&png.Encoder{CompressionLevel: png.NoCompression}).Encode(&file, pixels)
	return file.Bytes()
}

func pngSample() []byte { return pngOf(image.NewGray(image.Rect(0, 0, 8, 8))) }

func TestPreparedPicture(t *testing.T) {
	clear := image.NewNRGBA(image.Rect(0, 0, 4000, 61))
	for i := range clear.Pix {
		clear.Pix[i] = []byte{200, 100, 50, 128}[i%4]
	}
	data, err := prepare(pngOf(clear))
	if err != nil {
		t.Fatal(err)
	}
	pixels, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := pixels.At(1000, 15).RGBA()
	if pixels.Bounds() != image.Rect(0, 0, 2000, 31) || max(r>>8, 102)-min(r>>8, 98) > 4 || max(g>>8, 52)-min(g>>8, 48) > 4 || max(b>>8, 27)-min(b>>8, 23) > 4 {
		t.Errorf("got %v with colour %d %d %d, want half of 200 100 50 on black", pixels.Bounds(), r>>8, g>>8, b>>8)
	}
}

func TestRefusedPictures(t *testing.T) {
	const invalid = "Data gambar tidak valid atau resolusinya melebihi batas."
	for name, test := range map[string]struct {
		data    []byte
		message string
	}{
		"text": {[]byte("text"), invalid}, "cut": {pngSample()[:40], invalid},
		"too many pixels": {pngOf(image.NewGray(image.Rect(0, 0, 5001, 4000))), invalid},
		"GIF":             {[]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"), "Format gambar harus JPEG, PNG, atau WebP."},
	} {
		if _, err := prepare(test.data); apperr.Status(err) != 422 || err.Error() != test.message {
			t.Errorf("%s: got %d %v", name, apperr.Status(err), err)
		}
	}
}

func TestShrinksByAveraging(t *testing.T) {
	// Columns of 0 and 200 become an even grey, also when they do not divide evenly.
	source := image.NewRGBA(image.Rect(0, 0, 4000, 3))
	for i := range source.Pix {
		source.Pix[i] = 255
		if i%4 != 3 {
			source.Pix[i] = byte(i / 4 % 2 * 200)
		}
	}
	result := shrink(source)
	if result.Rect != image.Rect(0, 0, 2000, 2) || result.RGBAAt(0, 0) != (color.RGBA{100, 100, 100, 255}) || result.RGBAAt(1999, 1) != (color.RGBA{100, 100, 100, 255}) {
		t.Errorf("got %v %v %v", result.Rect, result.RGBAAt(0, 0), result.RGBAAt(1999, 1))
	}
	for _, size := range [][4]int{{2000, 20, 2000, 20}, {5000, 1, 2000, 1}, {3, 2001, 3, 2000}, {2333, 77, 2000, 66}, {199, 4001, 99, 2000}, {4000, 3, 2000, 2}} {
		if got := shrink(image.NewRGBA(image.Rect(0, 0, size[0], size[1]))).Rect; got != image.Rect(0, 0, size[2], size[3]) {
			t.Errorf("%dx%d became %v, want %dx%d", size[0], size[1], got, size[2], size[3])
		}
	}
	if got := overlaps(3, 2); !slices.Equal(got, []overlap{{0, 0, 2}, {1, 0, 1}, {1, 1, 1}, {2, 1, 2}}) {
		t.Errorf("three over two: %v", got)
	}
}
