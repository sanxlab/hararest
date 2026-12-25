package nsfw

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"

	_ "golang.org/x/image/webp"
)

const (
	maxPixels = 50_000_000
	maxWidth  = 1600
)

// page is an image the way a PDF holds it.
type page struct {
	width, height int
	colors        string // The name of the PDF color space.
	jpeg          []byte
}

// toPage makes a JPEG of bounded width. One that a PDF can show as it is stays
// unchanged, for time and quality, unless it takes more than share bytes.
func toPage(source []byte, share int64) (page, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(source))
	if err != nil {
		return page{}, err
	}
	if config.Width < 1 || config.Height < 1 || config.Width > maxPixels/config.Height {
		return page{}, errors.New("the image has no pixels or too many")
	}
	if format == "jpeg" && config.Width <= maxWidth && int64(len(source)) <= share && complete(source) {
		switch config.ColorModel {
		case color.YCbCrModel:
			return page{config.Width, config.Height, "DeviceRGB", source}, nil
		case color.GrayModel:
			return page{config.Width, config.Height, "DeviceGray", source}, nil
		}
	}

	picture, _, err := image.Decode(bytes.NewReader(source))
	if err != nil {
		return page{}, err
	}
	if format == "webp" {
		widenRange(picture)
	}
	if picture.Bounds().Dx() > maxWidth {
		picture = shrink(picture, maxWidth)
	}
	var written bytes.Buffer
	// Transparent parts become black: a JPEG has none.
	if err := jpeg.Encode(&written, picture, &jpeg.Options{Quality: 85}); err != nil {
		return page{}, err
	}
	colors := "DeviceRGB"
	if _, gray := picture.(*image.Gray); gray {
		colors = "DeviceGray"
	}
	return page{picture.Bounds().Dx(), picture.Bounds().Dy(), colors, written.Bytes()}, nil
}

// complete reports whether a JPEG has an end. A file that was cut stops inside
// its last scan; an earlier end belongs to a thumbnail.
func complete(file []byte) bool {
	return bytes.LastIndex(file, []byte{0xff, 0xd9}) > bytes.LastIndex(file, []byte{0xff, 0xda})
}

// widenRange corrects the colors of a lossy WebP. The decoder leaves them in
// the range of video, where black is 16 and white 235.
func widenRange(picture image.Image) {
	planes, _ := picture.(*image.YCbCr)
	if transparent, ok := picture.(*image.NYCbCrA); ok {
		planes = &transparent.YCbCr
	}
	if planes == nil {
		return
	}
	widen := func(plane []byte, zero, base, span float64) {
		var wide [256]byte
		for value := range wide {
			wide[value] = byte(min(max(math.Round((float64(value)-zero)*255/span+base), 0), 255))
		}
		for i, value := range plane {
			plane[i] = wide[value]
		}
	}
	widen(planes.Y, 16, 0, 219)
	widen(planes.Cb, 128, 128, 224)
	widen(planes.Cr, 128, 128, 224)
}

// shrink averages the pixels that become one. It reads the picture line by
// line; the scalers of x/image/draw need 32 bytes for nearly every pixel.
func shrink(picture image.Image, width int) *image.RGBA {
	from := picture.Bounds()
	height := max(1, int(math.RoundToEven(float64(from.Dy())*float64(width)/float64(from.Dx()))))
	small := image.NewRGBA(image.Rect(0, 0, width, height))
	columns, rows := overlaps(from.Dx(), width), overlaps(from.Dy(), height)

	line := image.NewRGBA(image.Rect(0, 0, from.Dx(), 1))
	// The sums for the row that is being filled and for the next one, with room
	// for the nothing that the last pixel leaves behind.
	current, next := make([]float64, 3*(width+1)), make([]float64, 3*(width+1))
	for y, row := range rows {
		draw.Draw(line, line.Rect, picture, from.Min.Add(image.Pt(0, y)), draw.Src)
		for x, column := range columns {
			for part := range 3 {
				value, left := float64(line.Pix[4*x+part]), 3*column.at+part
				current[left] += value * row.part * column.part
				current[left+3] += value * row.part * (1 - column.part)
				next[left] += value * (1 - row.part) * column.part
				next[left+3] += value * (1 - row.part) * (1 - column.part)
			}
		}
		if y+1 < len(rows) && rows[y+1].at == row.at {
			continue
		}
		area := float64(from.Dx()) / float64(width) * float64(from.Dy()) / float64(height)
		for x := range width {
			for part := range 3 {
				small.Pix[small.PixOffset(x, row.at)+part] = byte(math.Round(current[3*x+part] / area))
			}
			small.Pix[small.PixOffset(x, row.at)+3] = 255
		}
		clear(current)
		current, next = next, current
	}
	return small
}

// overlap says to which of the larger pixels a small one belongs and how much
// of it does. The rest belongs to the next one.
type overlap struct {
	at   int
	part float64
}

func overlaps(from, to int) []overlap {
	size := float64(from) / float64(to)
	all := make([]overlap, from)
	for i := range all {
		at := min(int(float64(i)/size), to-1)
		all[i] = overlap{at, min(1, float64(at+1)*size-float64(i))}
	}
	return all
}
