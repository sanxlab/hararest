package canvas

/*
#cgo pkg-config: libwebp
#include <webp/encode.h>
*/
import "C"

import (
	"errors"
	"image"
	"unsafe"
)

// EncodeWebP writes a picture as WebP without loss.
func EncodeWebP(picture *image.NRGBA) ([]byte, error) {
	var data *C.uint8_t
	size := picture.Rect.Size()
	length := C.WebPEncodeLosslessRGBA((*C.uint8_t)(&picture.Pix[0]), C.int(size.X), C.int(size.Y), C.int(picture.Stride), &data)
	if length == 0 {
		return nil, errors.New("cannot write the picture as WebP")
	}
	defer C.WebPFree(unsafe.Pointer(data))
	return C.GoBytes(unsafe.Pointer(data), C.int(length)), nil
}
