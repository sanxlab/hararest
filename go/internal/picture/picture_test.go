package picture

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
)

// Made with sharp, because Go cannot write WebP. The still ones are 4x2, half
// red and half see-through blue, or 16x16; the animations are 16x16 and start
// with a see-through red frame that is followed by a blue one.
var (
	losslessWebP         = decode64("UklGRiAAAABXRUJQVlA4TBMAAAAvA0AAEA8Q+z//D/yPCmWI6H8AAA==")
	lossyWebP            = decode64("UklGRmIAAABXRUJQVlA4WAoAAAAQAAAADwAADwAAQUxQSAoAAAABB1DAiAhERP8DVlA4IDIAAAAQAgCdASoQABAAAMASJaACdLoB+AH6AAPIAP7qZf/+kqYx5dv/SVv/3L2n6J8P+6OgAA==")
	animatedWebP         = decode64("UklGRtoAAABXRUJQVlA4WAoAAAASAAAADwAADwAAQU5JTQYAAAD/////AABBTk1GXgAAAAAAAAAAAA8AAA8AAGQAAAJBTFBICgAAAAEHUMCICERE/wNWUDggNAAAABACAJ0BKhAAEAAAwBIloAJ0ugH4AfgAA8gA/vyuUf+xmP2jP8kr/8P+/ik/8P+/+HSAAABBTk1GSAAAAAAAAAAAAA8AAA8AAGQAAABWUDggMAAAAPQBAJ0BKhAAEAAAABIloAJ0ugH4AARMAAD+/o00f/ik/8Un/ik//xSf/vvQG8DAAA==")
	animatedLosslessWebP = decode64("UklGRoQAAABXRUJQVlA4WAoAAAASAAAADwAADwAAQU5JTQYAAAD/////AABBTk1GKAAAAAAAAAAAAA8AAA8AAGQAAAJWUDhMDwAAAC8PwAMQBxBFjgIGIqL/AQBBTk1GKAAAAAAAAAAAAA8AAA8AAGQAAABWUDhMDwAAAC8PwAMABxBR5P4HIqL/AQA=")
)

func decode64(text string) []byte {
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		panic(err)
	}
	return data
}

func sample(encode func(*bytes.Buffer, image.Image) error) []byte {
	pixels := image.NewNRGBA(image.Rect(0, 0, 8, 4))
	for i := range pixels.Pix {
		pixels.Pix[i] = []byte{200, 40, 0, 255}[i%4]
	}
	var file bytes.Buffer
	if err := encode(&file, pixels); err != nil {
		panic(err)
	}
	return file.Bytes()
}

func jpegSample() []byte {
	return sample(func(file *bytes.Buffer, pixels image.Image) error { return jpeg.Encode(file, pixels, nil) })
}

func pngSample() []byte {
	return sample(func(file *bytes.Buffer, pixels image.Image) error { return png.Encode(file, pixels) })
}

func riff(chunks ...string) []byte {
	file := []byte("RIFF\x00\x00\x00\x00WEBP" + strings.Join(chunks, ""))
	binary.LittleEndian.PutUint32(file[4:], uint32(len(file)-8))
	return file
}

func riffChunk(name, content string) string {
	return name + string(binary.LittleEndian.AppendUint32(nil, uint32(len(content)))) + content + strings.Repeat("\x00", len(content)%2)
}

func withPNGChunk(name, content string) []byte {
	chunk := name + content
	chunk = string(binary.BigEndian.AppendUint32(nil, uint32(len(content)))) + chunk + string(binary.BigEndian.AppendUint32(nil, crc32.ChecksumIEEE([]byte(chunk))))
	return slices.Insert(pngSample(), 33, []byte(chunk)...)
}

func TestDecodesThePixelsOfEveryFormat(t *testing.T) {
	red, clear := color.NRGBA{200, 40, 0, 255}, color.NRGBA{}
	for _, test := range []struct {
		name    string
		data    []byte
		size    image.Point
		at      image.Point
		want    color.NRGBA
		inexact uint8
	}{
		{"JPEG", jpegSample(), image.Pt(8, 4), image.Pt(3, 3), red, 4},
		{"PNG", pngSample(), image.Pt(8, 4), image.Pt(7, 3), red, 0},
		{"lossless WebP", losslessWebP, image.Pt(4, 2), image.Pt(1, 1), color.NRGBA{255, 0, 0, 255}, 0},
		{"lossless WebP", losslessWebP, image.Pt(4, 2), image.Pt(2, 1), color.NRGBA{0, 0, 255, 128}, 0},
		{"lossy WebP", lossyWebP, image.Pt(16, 16), image.Pt(8, 8), color.NRGBA{0, 200, 0, 128}, 4},
		{"animated WebP", animatedWebP, image.Pt(16, 16), image.Pt(8, 8), color.NRGBA{200, 0, 0, 128}, 4},
		{"animated lossless WebP", animatedLosslessWebP, image.Pt(16, 16), image.Pt(15, 15), color.NRGBA{200, 0, 0, 128}, 0},
		{"small first frame", animate(8, 6, 1, 2, 3), image.Pt(8, 6), image.Pt(4, 5), color.NRGBA{0, 0, 255, 128}, 0},
		{"beside a small first frame", animate(8, 6, 1, 2, 3), image.Pt(8, 6), image.Pt(4, 3), clear, 0},
	} {
		picture, err := Decode(test.data, 256, "jpeg", "png", "webp")
		if err != nil {
			t.Errorf("%s: %v", test.name, err)
			continue
		}
		got := color.NRGBAModel.Convert(picture.At(test.at.X, test.at.Y)).(color.NRGBA)
		if picture.Bounds().Size() != test.size || !near(got, test.want, test.inexact) {
			t.Errorf("%s: %v at %v is %v, want %v", test.name, picture.Bounds(), test.at, got, test.want)
		}
	}
}

func near(a, b color.NRGBA, distance uint8) bool {
	for _, pair := range [][2]uint8{{a.R, b.R}, {a.G, b.G}, {a.B, b.B}, {a.A, b.A}} {
		if max(pair[0], pair[1])-min(pair[0], pair[1]) > distance {
			return false
		}
	}
	return true
}

// animate puts the 4x2 lossless picture on a canvas. The place is in steps of
// two pixels, as in the file; side is the claimed width of the frame minus one.
func animate(width, height, x, y, side byte) []byte {
	frame := string([]byte{x, 0, 0, y, 0, 0, side, 0, 0, 1, 0, 0, 100, 0, 0, 0}) + string(losslessWebP[12:])
	return riff(riffChunk("VP8X", string([]byte{0x12, 0, 0, 0, width - 1, 0, 0, height - 1, 0, 0})), riffChunk("ANIM", "\xff\xff\xff\xff\x00\x00"), riffChunk("ANMF", frame), riffChunk("ANMF", frame))
}

// The expected values follow libjpeg's formula, 9:3:3:1 around each pixel.
func TestMixesColoursBetweenPixels(t *testing.T) {
	for _, test := range []struct {
		ratio image.YCbCrSubsampleRatio
		want  []byte
	}{
		{image.YCbCrSubsampleRatio420, []byte{
			0, 40, 120, 160, 160,
			20, 60, 140, 180, 180,
			60, 100, 180, 220, 220}},
		{image.YCbCrSubsampleRatio422, []byte{
			0, 40, 120, 160, 160,
			80, 120, 200, 240, 240,
			80, 120, 200, 240, 240}},
		{image.YCbCrSubsampleRatio440, []byte{
			0, 160, 160, 160, 160,
			20, 180, 180, 180, 180,
			60, 220, 220, 220, 220}},
		{image.YCbCrSubsampleRatio444, []byte{
			0, 160, 160, 160, 160,
			80, 240, 240, 240, 240,
			80, 240, 240, 240, 240}},
		{image.YCbCrSubsampleRatio411, []byte{
			0, 0, 0, 0, 160,
			80, 80, 80, 80, 240,
			80, 80, 80, 80, 240}},
	} {
		pixels := image.NewYCbCr(image.Rect(0, 0, 5, 3), test.ratio)
		for at := range pixels.Cb { // The first row is 0 160 160…, all others are 80 240 240….
			pixels.Cb[at] = byte(min(at%pixels.CStride, 1)*160 + min(at/pixels.CStride, 1)*80)
		}
		var got []byte
		for y := range 3 {
			row := make([]byte, 5)
			colourRow(row, pixels.Cb, pixels, y)
			got = append(got, row...)
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("%v: got %v, want %v", test.ratio, got, test.want)
		}
	}
}

func TestRefusals(t *testing.T) {
	huge := pngSample()
	binary.BigEndian.PutUint32(huge[16:], 100_000)
	binary.BigEndian.PutUint32(huge[29:], crc32.ChecksumIEEE(huge[12:29]))
	for name, data := range map[string][]byte{
		"GIF": []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"), "TIFF": []byte("II*\x00\x08\x00\x00\x00"), "big-endian TIFF": []byte("MM\x00*\x00\x00\x00\x08"),
		"AVIF": []byte("\x00\x00\x00\x20ftypavif\x00\x00\x00\x00"), "SVG": []byte("\ufeff<?xml version='1.0'?>\n<svg xmlns='http://www.w3.org/2000/svg'/>"),
	} {
		if _, err := Decode(data, 256, "jpeg", "png", "webp"); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	for name, data := range map[string][]byte{
		"empty": nil, "text": []byte("just some text"), "BMP": []byte("BM" + strings.Repeat("\x00", 60)),
		"half a JPEG": jpegSample()[:300], "half a PNG": pngSample()[:50], "half a WebP": lossyWebP[:60], "too many pixels": huge,
		"frame beside the canvas": animate(8, 6, 3, 2, 3), "frame larger than its canvas": animate(2, 2, 0, 0, 3), "frame of another size": animate(8, 6, 0, 0, 1),
	} {
		if _, err := Decode(data, 256, "jpeg", "png", "webp"); err == nil || errors.Is(err, ErrFormat) || (name == "too many pixels") != errors.Is(err, errTooLarge) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if _, err := Decode(pngSample(), 31, "png"); !errors.Is(err, errTooLarge) {
		t.Errorf("32 pixels with a limit of 31: got %v", err)
	}
	if _, err := Decode(pngSample(), 32, "png"); err != nil {
		t.Errorf("32 pixels with a limit of 32: got %v", err)
	}
}

// entry is a number in EXIF data: a fraction, or a SHORT when below is 0.
type entry struct{ tag, above, below int }

func exif(order binary.AppendByteOrder, entries ...entry) string {
	start := map[bool]string{true: "II*\x00", false: "MM\x00*"}[order.String() == "LittleEndian"]
	directory := order.AppendUint16(order.AppendUint32([]byte(start), 8), uint16(len(entries)))
	var fractions []byte
	for _, e := range entries {
		directory = order.AppendUint16(directory, uint16(e.tag))
		if e.below == 0 {
			directory = order.AppendUint16(order.AppendUint16(order.AppendUint32(order.AppendUint16(directory, 3), 1), uint16(e.above)), 0)
			continue
		}
		directory = order.AppendUint32(order.AppendUint32(order.AppendUint16(directory, 5), 1), uint32(8+2+12*len(entries)+4+len(fractions)))
		fractions = order.AppendUint32(order.AppendUint32(fractions, uint32(e.above)), uint32(e.below))
	}
	return string(append(order.AppendUint32(directory, 0), fractions...))
}

func withSegments(segments ...string) []byte {
	file := jpegSample()
	return slices.Concat(file[:2], []byte(strings.Join(segments, "")), file[2:])
}

func segmentOf(marker byte, content string) string {
	return string(binary.BigEndian.AppendUint16([]byte{0xff, marker}, uint16(len(content)+2))) + content
}

func jfif(unit byte, x, y uint16) string {
	return segmentOf(0xe0, "JFIF\x00\x01\x01"+string(binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16([]byte{unit}, x), y))+"\x00\x00")
}

// The expected values are those of sharp for the same files.
func TestReadsDensityAndOrientation(t *testing.T) {
	little, big := binary.LittleEndian, binary.BigEndian
	app1 := func(exif string) string { return segmentOf(0xe1, "Exif\x00\x00"+exif) }
	turned := exif(big, entry{0x112, 6, 0})
	for _, test := range []struct {
		name        string
		data        []byte
		density     uint32
		orientation int
	}{
		{"nothing", jpegSample(), 2835, 1},
		{"JFIF without unit", withSegments(jfif(0, 100, 100)), 2835, 1},
		{"JFIF 1x1", withSegments(jfif(1, 1, 1)), 2835, 1},
		{"JFIF 1x300", withSegments(jfif(1, 1, 300)), 2835, 1},
		{"JFIF 200x300", withSegments(jfif(1, 200, 300)), 11811, 1},
		{"JFIF per centimetre", withSegments(jfif(2, 118, 118)), 11800, 1},
		{"JFIF of an unknown unit", withSegments(jfif(3, 90, 90)), 2835, 1},
		{"JFIF of nothing", withSegments(jfif(1, 0, 0)), 0, 1},
		{"EXIF", withSegments(app1(exif(little, entry{0x11a, 300, 1}, entry{0x11b, 150, 1}, entry{0x128, 2, 0}))), 5906, 1},
		{"EXIF without unit", withSegments(app1(exif(big, entry{0x11a, 300, 1}, entry{0x11b, 3000, 10}))), 11811, 1},
		{"EXIF per centimetre", withSegments(app1(exif(little, entry{0x11a, 118, 1}, entry{0x11b, 118, 1}, entry{0x128, 3, 0}))), 11800, 1},
		{"EXIF of an unknown unit", withSegments(app1(exif(little, entry{0x11a, 300, 1}, entry{0x11b, 300, 1}, entry{0x128, 9, 0}))), 2835, 1},
		{"EXIF before JFIF", withSegments(app1(exif(little, entry{0x11a, 300, 1}, entry{0x11b, 300, 1})), jfif(1, 96, 96)), 11811, 1},
		{"EXIF with one side", withSegments(jfif(1, 96, 96), app1(exif(little, entry{0x11b, 300, 1}))), 3780, 1},
		{"EXIF of nonsense", withSegments(jfif(1, 96, 96), app1("nothing useful")), 3780, 1},
		{"JPEG turned", withSegments(jfif(1, 96, 96), app1(turned)), 3780, 6},
		{"turned twice", withSegments(app1(exif(little, entry{0x112, 3, 0})), app1(turned)), 2835, 3},
		{"turned after padding", withSegments("\xff\xff", app1(turned)[1:]), 2835, 6},
		{"turned in an impossible way", withSegments(app1(exif(little, entry{0x112, 9, 0}))), 2835, 1},
		{"PNG", pngSample(), 2835, 1},
		{"PNG with density", withPNGChunk("pHYs", "\x00\x00\x00\x01\x00\x00\x2e\x23\x01"), 11811, 1},
		{"PNG with an aspect ratio", withPNGChunk("pHYs", "\x00\x00\x00\x01\x00\x00\x00\x01\x00"), 0, 1},
		{"PNG turned", withPNGChunk("eXIf", turned), 2835, 6},
		{"PNG with EXIF", withPNGChunk("eXIf", exif(big, entry{0x11a, 300, 1}, entry{0x11b, 300, 1})), 11811, 1},
		{"WebP", losslessWebP, 0, 1},
		{"WebP turned", riff(string(losslessWebP[12:]), riffChunk("EXIF", turned)), 0, 6},
		{"WebP turned, with prefix", riff(string(losslessWebP[12:]), riffChunk("EXIF", "Exif\x00\x00"+turned)), 0, 6},
	} {
		picture, err := Decode(test.data, 256, "jpeg", "png", "webp")
		if err != nil {
			t.Errorf("%s: %v", test.name, err)
		} else if picture.Density != test.density || picture.Orientation != test.orientation {
			t.Errorf("%s: density %d and orientation %d, want %d and %d", test.name, picture.Density, picture.Orientation, test.density, test.orientation)
		}
	}
}

func TestDamagedFilesDoNotPanic(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, file := range [][]byte{
		withSegments(jfif(1, 96, 96), segmentOf(0xe1, "Exif\x00\x00"+exif(binary.LittleEndian, entry{0x11a, 300, 1}, entry{0x11b, 300, 1}))),
		withPNGChunk("eXIf", exif(binary.BigEndian, entry{0x112, 6, 0})), lossyWebP, animatedWebP, animatedLosslessWebP, animate(8, 6, 1, 2, 3),
	} {
		for length := range file {
			_, _ = Decode(file[:length], 256, "jpeg", "png", "webp")
		}
		for range 500 {
			damaged := bytes.Clone(file)
			for range 1 + random.IntN(3) {
				damaged[random.IntN(len(damaged))] = byte(random.Uint32())
			}
			_, _ = Decode(damaged, 256, "jpeg", "png", "webp")
		}
	}
}

// testdata/animation.webp has two frames on a canvas of 60 × 40 pixels: white
// at 20, 10 with a size of 30 × 20, then black. It is lossy.
func TestReadsARealAnimation(t *testing.T) {
	data, err := os.ReadFile("testdata/animation.webp")
	if err != nil {
		t.Fatal(err)
	}
	picture, err := Decode(data, 60*40, "webp")
	if err != nil {
		t.Fatal(err)
	}
	if size := picture.Bounds().Size(); size != image.Pt(60, 40) {
		t.Fatalf("size %v", size)
	}
	for position, want := range map[image.Point]color.NRGBA{{5, 5}: {}, {35, 20}: {255, 255, 255, 255}, {55, 20}: {}, {21, 11}: {255, 255, 255, 255}} {
		got := color.NRGBAModel.Convert(picture.At(position.X, position.Y)).(color.NRGBA)
		if got.A != want.A || got.A > 0 && min(got.R, got.G, got.B) < 253 {
			t.Errorf("%v: %v, want %v", position, got, want)
		}
	}
}

func TestTakesOnlyTheFormatsAskedFor(t *testing.T) {
	file := sample(func(file *bytes.Buffer, pixels image.Image) error { return gif.Encode(file, pixels, nil) })
	picture, err := Decode(file, 256, "png", "gif")
	if err != nil {
		t.Fatal(err)
	}
	if got := color.NRGBAModel.Convert(picture.At(3, 2)).(color.NRGBA); picture.Bounds().Size() != image.Pt(8, 4) || got.R < 180 || got.G > 60 { // GIF has few colours.
		t.Errorf("a GIF became %v with %v", picture.Bounds(), got)
	}
	for name, test := range map[string]struct {
		data    []byte
		formats []string
	}{
		"a GIF":        {file, []string{"jpeg", "png", "webp"}},
		"a broken GIF": {file[:9], []string{"jpeg", "png", "webp"}},
		"a PNG":        {pngSample(), []string{"jpeg"}},
		"a TIFF":       {[]byte("II*\x00rest"), []string{"png", "gif"}},
	} {
		if _, err := Decode(test.data, 256, test.formats...); !errors.Is(err, ErrFormat) {
			t.Errorf("%s gave %v, want ErrFormat", name, err)
		}
	}
	if _, err := Decode(file[:9], 256, "gif"); err == nil || errors.Is(err, ErrFormat) {
		t.Errorf("a broken GIF gave %v", err)
	}
}

// Four rows of three pixels, each with its number as brightness.
func TestTurnsUpright(t *testing.T) {
	source := image.NewRGBA(image.Rect(0, 0, 3, 4))
	for i := range 12 {
		source.Set(i%3, i/3, color.RGBA{byte(i), 0, 0, 255})
	}
	for orientation, want := range map[int][]byte{
		1: {0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11},
		2: {2, 1, 0, 5, 4, 3, 8, 7, 6, 11, 10, 9},
		3: {11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0},
		4: {9, 10, 11, 6, 7, 8, 3, 4, 5, 0, 1, 2},
		5: {0, 3, 6, 9, 1, 4, 7, 10, 2, 5, 8, 11},
		6: {9, 6, 3, 0, 10, 7, 4, 1, 11, 8, 5, 2},
		7: {11, 8, 5, 2, 10, 7, 4, 1, 9, 6, 3, 0},
		8: {2, 5, 8, 11, 1, 4, 7, 10, 0, 3, 6, 9},
	} {
		var got []byte
		result := Upright(source, orientation)
		size := result.Bounds().Size()
		for y := range size.Y {
			for x := range size.X {
				got = append(got, result.At(x, y).(color.RGBA).R)
			}
		}
		if !slices.Equal(got, want) || (size.X == 4) != (orientation >= 5) {
			t.Errorf("orientation %d: got %v %v, want %v", orientation, size, got, want)
		}
	}
}
