package picture

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/draw"
	"slices"

	"golang.org/x/image/webp"
)

// decodeWebP turns the first frame of an animation into a file of its own,
// because the decoder knows only still pictures.
func decodeWebP(data []byte, canvas image.Rectangle) (image.Image, error) {
	frame := webpChunk(data, "ANMF")
	if len(frame) < 16 {
		return decodeStill(data)
	}
	number := func(at int) int { return int(frame[at]) | int(frame[at+1])<<8 | int(frame[at+2])<<16 }
	place := image.Rect(0, 0, number(6)+1, number(9)+1).Add(image.Pt(2*number(0), 2*number(3)))
	if !place.In(canvas) {
		return nil, errors.New("the first frame does not fit the animation")
	}
	const alpha = 0x10
	flags := []byte{0, 0, 0, 0}
	if bytes.HasPrefix(frame[16:], []byte("ALPH")) {
		flags[0] = alpha
	}
	still := slices.Concat([]byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00"), flags, frame[6:12], frame[16:])
	binary.LittleEndian.PutUint32(still[4:], uint32(len(still)-8))
	pixels, err := decodeStill(still)
	if err != nil {
		return nil, err
	}
	whole := image.NewNRGBA(canvas)
	draw.Draw(whole, place, pixels, image.Point{}, draw.Src)
	return whole, nil
}

func decodeStill(data []byte) (image.Image, error) {
	pixels, err := webp.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return toRGB(pixels, true), nil
}
