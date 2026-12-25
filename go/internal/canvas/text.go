package canvas

// #include <stdlib.h>
// #include "canvas.h"
import "C"

import (
	"unicode"
	"unsafe"
)

// Font is a font of the deployment image, or what Pango finds in its place.
type Font struct {
	Mono, Bold, Italic bool
	Size               float64
}

var (
	sans = C.CString("Noto Sans")
	mono = C.CString("Noto Sans Mono,DejaVu Sans Mono")

	english = C.CString("en")
)

// Align says which part of a text its position means.
type Align int

const (
	Left Align = iota
	Center
	Right
)

// TextSize is the extent of a text around its baseline, once for its ink and
// once for the line as the font defines it.
type TextSize struct{ Width, InkAscent, InkDescent, Ascent, Descent float64 }

func (c *Canvas) setFont(font Font) {
	if c.layout == nil {
		c.layout = C.canvas_layout(c.context)
	}
	family, weight, italic := sans, C.int(C.PANGO_WEIGHT_NORMAL), C.int(0)
	if font.Bold {
		weight = C.PANGO_WEIGHT_BOLD
	}
	if font.Mono {
		family = mono // It has no italic, and a slanted imitation looks bad.
	} else if font.Italic {
		italic = 1
	}
	C.canvas_font(c.layout, family, weight, italic, C.double(font.Size))
}

// pointer passes a text to C without a copy.
func pointer(text string) (*C.char, C.int) {
	if text == "" {
		return sans, 0
	}
	return (*C.char)(unsafe.Pointer(unsafe.StringData(text))), C.int(len(text))
}

func (c *Canvas) Measure(text string, font Font) TextSize {
	c.setFont(font)
	start, length := pointer(text)
	size := C.canvas_measure(c.context, c.layout, start, length)
	return TextSize{float64(size.width), float64(size.ink_ascent), float64(size.ink_descent), float64(size.ascent), float64(size.descent)}
}

// Text draws a line of text with its baseline at y, or with its middle there.
func (c *Canvas) Text(paint Paint, text string, font Font, x, y float64, align Align, middle bool) {
	c.setFont(font)
	start, length := pointer(text)
	vertical := C.int(0)
	if middle {
		vertical = 1
	}
	C.canvas_text_path(c.context, c.layout, start, length, C.double(x), C.double(y), C.int(align), vertical)
	paint.use(c.context)
	C.cairo_fill(c.context)
}

// Show draws a colourful letter, such as an emoji of a font, in a square.
func (c *Canvas) Show(text string, x, y, size float64) {
	c.setFont(Font{Size: size})
	start, length := pointer(text)
	C.canvas_show(c.context, c.layout, start, length, C.double(x), C.double(y), C.double(size))
}

// Break says what starts at a position of a text: a letter, which may be
// several characters, or a word.
type Break struct{ Character, Word bool }

// Breaks returns the breaks before every character of text and at its end.
func Breaks(text string) []Break {
	characters := []rune(text)
	attributes := make([]C.PangoLogAttr, len(characters)+1)
	start, length := pointer(text)
	C.pango_get_log_attrs(start, length, -1, C.pango_language_from_string(english), &attributes[0], C.int(len(attributes)))
	breaks := make([]Break, len(attributes))
	for i := range attributes {
		// The C struct is a set of bit fields, which cgo cannot name.
		const lineBreak, cursorPosition, wordBoundary = 1 << 0, 1 << 4, 1 << 12
		bits := *(*uint32)(unsafe.Pointer(&attributes[i]))
		breaks[i] = Break{Character: bits&cursorPosition != 0, Word: bits&wordBoundary != 0}
		// Where words are written without spaces, a dictionary knows the breaks.
		if i > 0 && i < len(characters) && spaceless(characters[i-1]) && spaceless(characters[i]) {
			breaks[i].Word = bits&lineBreak != 0
		}
	}
	return breaks
}

func spaceless(r rune) bool {
	return unicode.In(r, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}
