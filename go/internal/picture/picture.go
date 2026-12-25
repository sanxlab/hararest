// Package picture reads pictures from outside. It is written in Go alone, so a
// malicious file cannot damage memory.
package picture

import (
	"bytes"
	"errors"
	"image"
	_ "image/gif" // These and WebP are the formats that Decode knows.
	_ "image/jpeg"
	_ "image/png"
	"regexp"
	"slices"

	"golang.org/x/image/draw"
	"golang.org/x/image/math/f64"
)

// ErrFormat is the error for a picture in another format than the caller takes.
var ErrFormat = errors.New("the picture has another format")

var (
	errTooLarge = errors.New("the picture has too many pixels")

	// TIFF, AVIF and SVG.
	unknownFormats = regexp.MustCompile(`(?s)^(II\*\x00|MM\x00\*|.{4}ftyp)|<svg`)
)

// Picture is a decoded file.
type Picture struct {
	image.Image
	Orientation int    // What Upright needs: the EXIF value, 1 to 8.
	Density     uint32 // Pixels per metre from top to bottom, or 0 when unknown.
}

// Decode reads a picture of at most maxPixels in one of formats: gif, jpeg, png
// or webp. Of an animation it reads the first frame.
func Decode(data []byte, maxPixels int, formats ...string) (*Picture, error) {
	// A few bytes can stand for gigabytes of pixels, so the header comes first.
	header, format, err := image.DecodeConfig(bytes.NewReader(data))
	if format != "" && !slices.Contains(formats, format) || format == "" && unknownFormats.Match(data[:min(len(data), 1000)]) {
		return nil, ErrFormat
	} else if err != nil {
		return nil, err
	}
	if header.Width*header.Height > maxPixels {
		return nil, errTooLarge
	}
	var pixels image.Image
	if format == "webp" {
		pixels, err = decodeWebP(data, image.Rect(0, 0, header.Width, header.Height))
	} else {
		pixels, _, err = image.Decode(bytes.NewReader(data))
	}
	if err != nil {
		return nil, err
	}
	picture := &Picture{Image: toRGB(pixels, false)}
	picture.readMetadata(data, format)
	return picture, nil
}

// Upright turns pixels that were stored with this EXIF orientation.
func Upright(pixels image.Image, orientation int) image.Image {
	size := pixels.Bounds()
	w, h := float64(size.Dx()), float64(size.Dy())
	// Each matrix takes a point of the source to its place in the result.
	matrix, turned := map[int]f64.Aff3{
		2: {-1, 0, w, 0, 1, 0},
		3: {-1, 0, w, 0, -1, h},
		4: {1, 0, 0, 0, -1, h},
		5: {0, 1, 0, 1, 0, 0},
		6: {0, -1, h, 1, 0, 0},
		7: {0, -1, h, -1, 0, w},
		8: {0, 1, 0, -1, 0, w},
	}[orientation]
	if !turned {
		return pixels
	}
	if orientation >= 5 {
		size = image.Rect(0, 0, size.Dy(), size.Dx())
	}
	result := image.NewRGBA(size)
	draw.NearestNeighbor.Transform(result, matrix, pixels, pixels.Bounds(), draw.Src, nil)
	return result
}
