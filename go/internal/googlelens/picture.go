package googlelens

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"math"

	"golang.org/x/image/draw"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/picture"
)

const (
	maxPixels = 20_000_000
	maxSide   = 2000
)

// prepare makes the JPEG that is searched. It has no metadata, so the place
// and time of a photo stay here.
func prepare(upload []byte) ([]byte, error) {
	decoded, err := picture.Decode(upload, maxPixels, "jpeg", "png", "webp")
	if errors.Is(err, picture.ErrFormat) {
		return nil, apperr.New(422, "Format gambar harus JPEG, PNG, atau WebP.")
	} else if err != nil {
		return nil, apperr.New(422, "Data gambar tidak valid atau resolusinya melebihi batas.")
	}
	var file bytes.Buffer
	pixels := picture.Upright(shrink(flatten(decoded.Image)), decoded.Orientation)
	if err := jpeg.Encode(&file, pixels, &jpeg.Options{Quality: 88}); err != nil {
		return nil, err
	}
	return file.Bytes(), nil
}

// flatten puts a picture on black, because a JPEG cannot be see-through.
func flatten(source image.Image) *image.RGBA {
	if ready, ok := source.(*image.RGBA); ok && ready.Opaque() {
		return ready
	}
	result := image.NewRGBA(source.Bounds())
	draw.Draw(result, result.Rect, image.Black, image.Point{}, draw.Src)
	draw.Draw(result, result.Rect, source, result.Rect.Min, draw.Over)
	return result
}

// shrink fits a picture into maxSide by averaging the pixels that fall
// together. The scalers of golang.org/x/image would need seconds, or 250 MB,
// for the largest uploads.
func shrink(source *image.RGBA) *image.RGBA {
	size := source.Rect.Size()
	scale := maxSide / float64(max(size.X, size.Y))
	if scale >= 1 {
		return source
	}
	side := func(length int) int { return max(1, int(math.Round(float64(length)*scale))) }
	result := image.NewRGBA(image.Rect(0, 0, side(size.X), side(size.Y)))

	columns, area := overlaps(size.X, result.Rect.Dx()), uint64(size.X)*uint64(size.Y)
	narrow, sums := make([]uint64, result.Stride), make([]uint64, result.Stride)
	last, filled := -1, 0
	for _, row := range overlaps(size.Y, result.Rect.Dy()) {
		if row.source != last {
			last = row.source
			clear(narrow)
			pixels := source.Pix[last*source.Stride:]
			for _, column := range columns {
				for channel := range 4 {
					narrow[4*column.target+channel] += uint64(column.share) * uint64(pixels[4*column.source+channel])
				}
			}
		}
		for i, value := range narrow {
			sums[i] += uint64(row.share) * value
		}
		if filled += row.share; filled == size.Y {
			for i, sum := range sums {
				result.Pix[row.target*result.Stride+i] = byte((sum + area/2) / area)
			}
			clear(sums)
			filled = 0
		}
	}
	return result
}

// overlap says how much of a source row or column falls on one of the target.
type overlap struct{ source, target, share int }

// overlaps lays from sources along fewer targets. A source has as many shares
// as there are targets, and a target takes as many as there are sources.
func overlaps(from, to int) []overlap {
	result := make([]overlap, 0, from+to)
	target, room := 0, from
	for source := range from {
		for left := to; left > 0; {
			if room == 0 {
				target, room = target+1, from
			}
			share := min(left, room)
			result = append(result, overlap{source, target, share})
			left, room = left-share, room-share
		}
	}
	return result
}
