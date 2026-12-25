package picture

import (
	"bytes"
	"encoding/binary"
	"math"
)

const (
	tagOrientation = 0x112
	tagXResolution = 0x11a
	tagYResolution = 0x11b
	tagUnit        = 0x128

	perInch       = 1 / 0.0254
	perCentimetre = 100
	usualDensity  = 72 * perInch
)

// readMetadata sees the same values as sharp (libvips), which the Node server
// used. Tesseract reads some pictures differently when the density changes.
func (p *Picture) readMetadata(data []byte, format string) {
	var exif map[uint16]float64
	switch format {
	case "jpeg":
		exif = exifNumbers(jpegSegment(data, 0xe1, "Exif\x00\x00"))
		p.Density = density(exif, jfifDensity(jpegSegment(data, 0xe0, "JFIF\x00")))
	case "png":
		exif = exifNumbers(pngChunk(data, "eXIf"))
		p.Density = density(exif, pngDensity(pngChunk(data, "pHYs")))
	case "webp":
		exif = exifNumbers(bytes.TrimPrefix(webpChunk(data, "EXIF"), []byte("Exif\x00\x00")))
	}
	p.Orientation = 1
	if value := exif[tagOrientation]; value >= 1 && value <= 8 {
		p.Orientation = int(value)
	}
}

func jfifDensity(header []byte) float64 {
	if len(header) < 7 {
		return usualDensity
	}
	unit, x, y := header[2], binary.BigEndian.Uint16(header[3:]), binary.BigEndian.Uint16(header[5:])
	switch {
	case x == 1 || y == 1: // An aspect ratio, whatever the unit says.
	case unit == 1:
		return float64(y) * perInch
	case unit == 2:
		return float64(y) * perCentimetre
	}
	return usualDensity
}

func pngDensity(size []byte) float64 {
	const metre = 1
	switch {
	case len(size) != 9:
		return usualDensity
	case size[8] != metre: // Only an aspect ratio.
		return 0
	}
	return float64(binary.BigEndian.Uint32(size[4:]))
}

// density prefers EXIF to what the format itself says.
func density(exif map[uint16]float64, format float64) uint32 {
	_, hasX := exif[tagXResolution]
	if y, hasY := exif[tagYResolution]; hasX && hasY {
		switch unit, known := exif[tagUnit]; {
		case !known || unit == 2:
			format = y * perInch
		case unit == 3:
			format = y * perCentimetre
		}
	}
	return uint32(min(math.Round(format), math.MaxInt32))
}

// exifNumbers reads the numbers in the first directory of EXIF data by tag.
func exifNumbers(data []byte) map[uint16]float64 {
	var order binary.ByteOrder = binary.LittleEndian
	if bytes.HasPrefix(data, []byte("MM\x00*")) {
		order = binary.BigEndian
	} else if !bytes.HasPrefix(data, []byte("II*\x00")) {
		return nil
	}
	// Outside the data are zeros, so damaged offsets do no harm.
	read := func(at, size int) []byte {
		if at > len(data)-size {
			return make([]byte, size)
		}
		return data[at : at+size]
	}
	numbers := map[uint16]float64{}
	directory := int(order.Uint32(read(4, 4)))
	for i := range int(order.Uint16(read(directory, 2))) {
		entry := read(directory+2+12*i, 12)
		tag, value := order.Uint16(entry), entry[8:]
		switch kind := order.Uint16(entry[2:]); kind {
		case 3:
			numbers[tag] = float64(order.Uint16(value))
		case 4:
			numbers[tag] = float64(order.Uint32(value))
		case 5:
			fraction := read(int(order.Uint32(value)), 8)
			numbers[tag] = 0
			if below := order.Uint32(fraction[4:]); below != 0 {
				numbers[tag] = float64(order.Uint32(fraction)) / float64(below)
			}
		}
	}
	return numbers
}

// jpegSegment returns what follows start in the first such segment.
func jpegSegment(data []byte, marker byte, start string) []byte {
	const startOfScan = 0xda
	for rest := data[2:]; len(rest) >= 4 && rest[0] == 0xff && rest[1] != startOfScan; {
		if rest[1] == 0xff { // Padding.
			rest = rest[1:]
			continue
		}
		size := 2 + int(binary.BigEndian.Uint16(rest[2:]))
		if size < 4 || size > len(rest) {
			break
		}
		if content, found := bytes.CutPrefix(rest[4:size], []byte(start)); found && rest[1] == marker {
			return content
		}
		rest = rest[size:]
	}
	return nil
}

func pngChunk(data []byte, name string) []byte {
	for rest := data[8:]; len(rest) >= 12; {
		size := int(binary.BigEndian.Uint32(rest))
		if size > len(rest)-12 {
			break
		}
		if string(rest[4:8]) == name {
			return rest[8 : 8+size]
		}
		rest = rest[12+size:]
	}
	return nil
}

func webpChunk(data []byte, name string) []byte {
	for rest := data[12:]; len(rest) >= 8; {
		size := int(binary.LittleEndian.Uint32(rest[4:]))
		if size > len(rest)-8 {
			break
		}
		if string(rest[:4]) == name {
			return rest[8 : 8+size]
		}
		rest = rest[min(len(rest), 8+size+size%2):]
	}
	return nil
}
