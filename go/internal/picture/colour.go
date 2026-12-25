package picture

import "image"

// toRGB converts lossy pictures like libjpeg and libwebp. Go's own conversion
// would do for people, but Tesseract can read coloured text quite differently
// when edges change a little.
func toRGB(pixels image.Image, video bool) image.Image {
	switch lossy := pixels.(type) {
	case *image.YCbCr:
		return &image.RGBA{Pix: convert(lossy, video), Stride: 4 * lossy.Rect.Dx(), Rect: lossy.Rect}
	case *image.NYCbCrA:
		size := lossy.Rect.Size()
		result := &image.NRGBA{Pix: convert(&lossy.YCbCr, video), Stride: 4 * size.X, Rect: lossy.Rect}
		for y := range size.Y {
			for x, alpha := range lossy.A[y*lossy.AStride:][:size.X] {
				result.Pix[y*result.Stride+4*x+3] = alpha
			}
		}
		return result
	}
	return pixels
}

// convert returns red, green, blue and full opacity for every pixel. JPEG uses
// all values of a byte. With video, brightness goes from 16 to 235 and colour
// from 16 to 240, as in WebP; image.YCbCr does not know that kind, so the
// pictures of golang.org/x/image/webp look washed out without this.
func convert(pixels *image.YCbCr, video bool) []byte {
	black, light, redCr, greenCb, greenCr, blueCb := 0, 65536, 91881, -22554, -46802, 116130
	if video {
		black, light, redCr, greenCb, greenCr, blueCb = 16, 76309, 104597, -25675, -53279, 132201
	}
	clamp := func(value int) byte { return byte(min(max(value>>16, 0), 255)) }

	size := pixels.Rect.Size()
	result := make([]byte, 0, 4*size.X*size.Y)
	cb, cr := make([]byte, size.X), make([]byte, size.X)
	for y := range size.Y {
		colourRow(cb, pixels.Cb, pixels, y)
		colourRow(cr, pixels.Cr, pixels, y)
		for x, value := range pixels.Y[y*pixels.YStride:][:size.X] {
			bright := (int(value)-black)*light + 1<<15
			blue, red := int(cb[x])-128, int(cr[x])-128
			result = append(result, clamp(bright+redCr*red), clamp(bright+greenCb*blue+greenCr*red), clamp(bright+blueCb*blue), 255)
		}
	}
	return result
}

// colourRow fills row y of a plane that may hold one colour for several pixels.
// It mixes that colour with those around it, 9:3:3:1, instead of repeating it.
func colourRow(row, plane []byte, pixels *image.YCbCr, y int) {
	across, down := 2, 2
	switch pixels.SubsampleRatio {
	case image.YCbCrSubsampleRatio420:
	case image.YCbCrSubsampleRatio422:
		down = 1
	case image.YCbCrSubsampleRatio440:
		across = 1
	case image.YCbCrSubsampleRatio444:
		across, down = 1, 1
	default: // Rare ratios are repeated, also by libjpeg.
		for x := range row {
			row[x] = plane[pixels.COffset(x, y)]
		}
		return
	}
	near, far := plane[y/down*pixels.CStride:], plane[neighbour(y, down, pixels.Rect.Dy())*pixels.CStride:]
	for x := range row {
		a, b := x/across, neighbour(x, across, len(row))
		// Like libjpeg, round the second pixel of each pair down.
		row[x] = byte((9*int(near[a]) + 3*int(near[b]) + 3*int(far[a]) + int(far[b]) + 8 - x%2) / 16)
	}
}

// neighbour is the second nearest sample to a pixel: the one before for the
// first of two pixels that share a sample, and the one after for the second.
func neighbour(pixel, step, size int) int {
	if step == 1 {
		return pixel
	}
	return min(max(pixel/2+pixel%2*2-1, 0), (size-1)/2)
}
