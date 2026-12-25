// Package canvas draws pictures with Cairo and Pango, the libraries behind the
// HTML canvas of the Node version. It is not safe for concurrent use.
package canvas

/*
#cgo pkg-config: cairo pangocairo
#cgo CFLAGS: -O3
#cgo LDFLAGS: -lm
#include <stdlib.h>
#include "canvas.h"
*/
import "C"

import (
	"errors"
	"image"
	"image/draw"
	"math"
	"strconv"
	"unsafe"
)

// Studio owns the canvases of one picture. Close frees all of them: their
// memory is invisible to Go's garbage collector.
type Studio struct{ canvases []*Canvas }

func (s *Studio) Close() {
	for _, canvas := range s.canvases {
		if canvas.layout != nil {
			C.g_object_unref(C.gpointer(canvas.layout))
		}
		C.cairo_destroy(canvas.context)
		C.cairo_surface_destroy(canvas.surface)
	}
	s.canvases = nil
}

// New returns a transparent canvas. Fractions of a pixel are cut off.
func (s *Studio) New(width, height float64) *Canvas {
	return s.keep(C.cairo_image_surface_create(C.CAIRO_FORMAT_ARGB32, C.int(width), C.int(height)))
}

func (s *Studio) keep(surface *C.cairo_surface_t) *Canvas {
	canvas := &Canvas{
		Width: int(C.cairo_image_surface_get_width(surface)), Height: int(C.cairo_image_surface_get_height(surface)),
		surface: surface, context: C.cairo_create(surface),
	}
	C.cairo_set_line_width(canvas.context, 1)
	s.canvases = append(s.canvases, canvas)
	return canvas
}

// FromPicture returns a canvas that shows a picture. A side longer than limit
// pixels is scaled down to it; 0 means no limit.
func (s *Studio) FromPicture(picture image.Image, limit int) *Canvas {
	bounds := picture.Bounds()
	longest := max(bounds.Dx(), bounds.Dy())
	if limit == 0 || longest <= limit {
		return s.average(picture, 1)
	}
	// Averaging blocks of pixels first saves memory, and most of the work of the
	// better filter after it.
	canvas := s.average(picture, longest/limit)
	return s.Resize(canvas, float64(limit)/float64(max(canvas.Width, canvas.Height)))
}

// average turns every block of n × n pixels into one.
func (s *Studio) average(picture image.Image, n int) *Canvas {
	bounds := picture.Bounds()
	canvas := s.New(float64((bounds.Dx()+n-1)/n), float64((bounds.Dy()+n-1)/n))
	if canvas.Err() != nil {
		return canvas
	}
	pixels, stride := canvas.data(), canvas.stride()
	rows := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), n))
	for y := range canvas.Height {
		part := image.Rect(0, 0, bounds.Dx(), min(n, bounds.Dy()-y*n))
		draw.Draw(rows, part, picture, bounds.Min.Add(image.Pt(0, y*n)), draw.Src)
		if n == 1 { // Nothing to add up, which is much faster.
			target := pixels[y*stride:]
			for i := 0; i < len(rows.Pix); i += 4 {
				target[i], target[i+1], target[i+2], target[i+3] = rows.Pix[i+2], rows.Pix[i+1], rows.Pix[i], rows.Pix[i+3]
			}
			continue
		}
		for x := range canvas.Width {
			block := part.Intersect(image.Rect(x*n, 0, (x+1)*n, n))
			var sum [4]int
			for row := range block.Dy() {
				line := rows.Pix[row*rows.Stride:]
				for i := block.Min.X * 4; i < block.Max.X*4; i++ {
					sum[i&3] += int(line[i])
				}
			}
			count := block.Dx() * block.Dy()
			target := pixels[y*stride+x*4:][:4]
			target[2], target[1], target[0], target[3] = byte(sum[0]/count), byte(sum[1]/count), byte(sum[2]/count), byte(sum[3]/count)
		}
	}
	C.cairo_surface_mark_dirty(canvas.surface)
	return canvas
}

// Resize returns a scaled copy of a picture.
func (s *Studio) Resize(picture *Canvas, scale float64) *Canvas {
	size := func(side int) float64 { return max(1, math.RoundToEven(float64(side)*scale)) }
	canvas := s.New(size(picture.Width), size(picture.Height))
	C.canvas_resize(canvas.surface, picture.surface, C.double(1/scale))
	return canvas
}

// Canvas is a picture that can be drawn on. Its methods follow those of the
// HTML canvas, without its hidden state: colours, fonts and shadows are
// arguments.
type Canvas struct {
	Width, Height int
	surface       *C.cairo_surface_t
	context       *C.cairo_t
	layout        *C.PangoLayout
}

func (c *Canvas) stride() int { return int(C.cairo_image_surface_get_stride(c.surface)) }

func (c *Canvas) data() []byte {
	C.cairo_surface_flush(c.surface)
	return unsafe.Slice((*byte)(C.cairo_image_surface_get_data(c.surface)), c.stride()*c.Height)
}

// Picture returns a copy of what is drawn.
func (c *Canvas) Picture() *image.NRGBA {
	picture := image.NewNRGBA(image.Rect(0, 0, c.Width, c.Height))
	source, stride := c.data(), c.stride()
	for y := range c.Height {
		from, to := source[y*stride:][:c.Width*4], picture.Pix[y*picture.Stride:][:c.Width*4]
		for i := 0; i+3 < len(from); i += 4 {
			switch alpha := int(from[i+3]); alpha {
			case 0:
			case 255:
				to[i], to[i+1], to[i+2], to[i+3] = from[i+2], from[i+1], from[i], 255
			default:
				full := func(part byte) byte { return byte((int(part)*255 + alpha/2) / alpha) }
				to[i], to[i+1], to[i+2], to[i+3] = full(from[i+2]), full(from[i+1]), full(from[i]), byte(alpha)
			}
		}
	}
	return picture
}

// Err reports what went wrong in the drawing calls so far.
func (c *Canvas) Err() error {
	for _, status := range []C.cairo_status_t{C.cairo_status(c.context), C.cairo_surface_status(c.surface)} {
		if status != C.CAIRO_STATUS_SUCCESS {
			return errors.New("cairo: " + C.GoString(C.cairo_status_to_string(status)))
		}
	}
	return nil
}

// Color is a colour with every part from 0 to 1.
type Color struct{ R, G, B, A float64 }

// Hex reads #rrggbb.
func Hex(text string) Color {
	value, _ := strconv.ParseUint(text[1:], 16, 32)
	return Color{float64(value>>16&255) / 255, float64(value>>8&255) / 255, float64(value&255) / 255, 1}
}

// Alpha returns the colour with another opacity.
func (c Color) Alpha(alpha float64) Color { c.A = alpha; return c }

// Paint is a Color, Gradient or Tiles.
type Paint interface{ use(context *C.cairo_t) }

func (c Color) use(context *C.cairo_t) {
	C.cairo_set_source_rgba(context, C.double(c.R), C.double(c.G), C.double(c.B), C.double(c.A))
}

// Gradient runs from one colour to another between two points or, when Radius
// is set, from the first point outwards.
type Gradient struct {
	X0, Y0, X1, Y1, Radius float64
	From, To               Color
}

func (g Gradient) use(context *C.cairo_t) {
	pattern := C.cairo_pattern_create_linear(C.double(g.X0), C.double(g.Y0), C.double(g.X1), C.double(g.Y1))
	if g.Radius > 0 {
		C.cairo_pattern_destroy(pattern)
		pattern = C.cairo_pattern_create_radial(C.double(g.X0), C.double(g.Y0), 0, C.double(g.X0), C.double(g.Y0), C.double(g.Radius))
	}
	for offset, color := range []Color{g.From, g.To} {
		C.cairo_pattern_add_color_stop_rgba(pattern, C.double(offset), C.double(color.R), C.double(color.G), C.double(color.B), C.double(color.A))
	}
	C.cairo_set_source(context, pattern)
	C.cairo_pattern_destroy(pattern)
}

// Tiles repeats a picture.
type Tiles struct{ *Canvas }

func (t Tiles) use(context *C.cairo_t) {
	C.cairo_set_source_surface(context, t.surface, 0, 0)
	C.cairo_pattern_set_extend(C.cairo_get_source(context), C.CAIRO_EXTEND_REPEAT)
}

func (c *Canvas) Save()                  { C.cairo_save(c.context) }
func (c *Canvas) Restore()               { C.cairo_restore(c.context) }
func (c *Canvas) Translate(x, y float64) { C.cairo_translate(c.context, C.double(x), C.double(y)) }
func (c *Canvas) Rotate(angle float64)   { C.cairo_rotate(c.context, C.double(angle)) }
func (c *Canvas) MoveTo(x, y float64)    { C.cairo_move_to(c.context, C.double(x), C.double(y)) }
func (c *Canvas) LineTo(x, y float64)    { C.cairo_line_to(c.context, C.double(x), C.double(y)) }
func (c *Canvas) ClosePath()             { C.cairo_close_path(c.context) }
func (c *Canvas) Clip()                  { C.cairo_clip_preserve(c.context) }
func (c *Canvas) BeginPath()             { C.cairo_new_path(c.context) }
func (c *Canvas) QuadTo(x1, y1, x2, y2 float64) {
	C.canvas_quad_to(c.context, C.double(x1), C.double(y1), C.double(x2), C.double(y2))
}

func (c *Canvas) CurveTo(x1, y1, x2, y2, x3, y3 float64) {
	C.cairo_curve_to(c.context, C.double(x1), C.double(y1), C.double(x2), C.double(y2), C.double(x3), C.double(y3))
}

// ArcTo rounds the corner at the first point on the way to the second.
func (c *Canvas) ArcTo(x1, y1, x2, y2, radius float64) {
	C.canvas_arc_to(c.context, C.double(x1), C.double(y1), C.double(x2), C.double(y2), C.double(radius))
}

func (c *Canvas) Circle(x, y, radius float64) {
	C.cairo_arc(c.context, C.double(x), C.double(y), C.double(radius), 0, 2*math.Pi)
}

// Fill fills the path and keeps it.
func (c *Canvas) Fill(paint Paint) {
	paint.use(c.context)
	C.cairo_fill_preserve(c.context)
}

// Stroke draws the path and keeps it.
func (c *Canvas) Stroke(paint Paint, width float64) {
	paint.use(c.context)
	C.cairo_set_line_width(c.context, C.double(width))
	C.cairo_stroke_preserve(c.context)
}

func (c *Canvas) FillRect(paint Paint, x, y, width, height float64) {
	c.fillRect(paint, x, y, width, height, C.CAIRO_OPERATOR_OVER)
}

// Tint replaces the colours of what is drawn and keeps its shape.
func (c *Canvas) Tint(paint Paint) {
	c.fillRect(paint, 0, 0, float64(c.Width), float64(c.Height), C.CAIRO_OPERATOR_IN)
}

// Erase removes what is drawn as far as paint is opaque.
func (c *Canvas) Erase(paint Paint, x, y, width, height float64) {
	c.fillRect(paint, x, y, width, height, C.CAIRO_OPERATOR_DEST_OUT)
}

func (c *Canvas) fillRect(paint Paint, x, y, width, height float64, operator C.cairo_operator_t) {
	C.cairo_new_path(c.context)
	C.cairo_rectangle(c.context, C.double(x), C.double(y), C.double(width), C.double(height))
	paint.use(c.context)
	C.cairo_set_operator(c.context, operator)
	C.cairo_fill(c.context)
	C.cairo_set_operator(c.context, C.CAIRO_OPERATOR_OVER)
}

// Rect is a part of a picture.
type Rect struct{ X, Y, W, H float64 }

// Shadow is drawn under a picture.
type Shadow struct {
	Color      Color
	Blur, X, Y float64
}

// Drawing says how to draw a picture. The zero values mean the whole picture
// at its own size, opaque and without a shadow.
type Drawing struct {
	From   Rect
	W, H   float64
	Alpha  float64
	Shadow *Shadow
}

// Draw puts a picture at (x, y).
func (c *Canvas) Draw(picture *Canvas, x, y float64, how Drawing) {
	if how.From == (Rect{}) {
		how.From = Rect{0, 0, float64(picture.Width), float64(picture.Height)}
	}
	if how.W == 0 && how.H == 0 {
		how.W, how.H = how.From.W, how.From.H
	}
	if how.Alpha == 0 {
		how.Alpha = 1
	}
	var shade *C.shadow
	if s := how.Shadow; s != nil {
		shade = &C.shadow{
			color: C.color{C.double(s.Color.R), C.double(s.Color.G), C.double(s.Color.B), C.double(s.Color.A)},
			blur:  C.int(s.Blur), x: C.double(s.X), y: C.double(s.Y),
		}
	}
	C.canvas_draw(c.context, picture.surface, C.double(how.From.X), C.double(how.From.Y), C.double(how.From.W), C.double(how.From.H),
		C.double(x), C.double(y), C.double(how.W), C.double(how.H), C.double(how.Alpha), shade)
}
