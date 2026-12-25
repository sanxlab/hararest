// Package ocr reads the text in pictures with Tesseract.
package ocr

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/draw"
	"image/png"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/picture"
	"github.com/sanxlab/hararest/go/internal/proc"
	"github.com/sanxlab/hararest/go/internal/web"
)

const (
	maxPixels = 16_000_000
	maxText   = 5 << 20
)

// Service reads at most two pictures at once and refuses more.
type Service struct{ capacity *limiter.Limiter }

// New returns the service.
func New() *Service { return &Service{limiter.New(2, 0, 0)} }

// Routes returns the endpoint, which takes an uploaded picture.
func (s *Service) Routes() []web.Route {
	return []web.Route{{Method: "POST", Path: "/", Handler: s.extract}}
}

func (s *Service) extract(w http.ResponseWriter, r *http.Request) error {
	upload := web.Body(r)
	if len(upload) == 0 || !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "image/") {
		return apperr.New(400, "No image buffer provided in request body.")
	}
	var text string
	err := s.capacity.Do(r.Context(), func() (err error) {
		text, err = read(r.Context(), upload)
		return err
	})
	if errors.Is(err, limiter.ErrBusy) {
		err = apperr.New(503, "OCR engine is busy. Try again shortly.")
	}
	if err != nil {
		return err
	}
	return web.Success(w, r, struct {
		Text string `json:"text"`
	}{text})
}

func read(ctx context.Context, upload []byte) (string, error) {
	// Tesseract's own decoders never see the upload, only pixels of a known size.
	decoded, err := picture.Decode(upload, maxPixels, "jpeg", "png", "webp")
	if errors.Is(err, picture.ErrFormat) {
		return "", apperr.New(422, "OCR images must be PNG, JPEG, or WebP.")
	} else if err != nil {
		return "", apperr.New(422, "OCR image is invalid or exceeds the pixel limit.")
	}
	file, err := encode(decoded)
	if err != nil {
		return "", err
	}
	output, err := proc.Run(ctx, proc.Command{
		Path: "tesseract", Args: []string{"-", "stdout", "-l", "ind+eng"}, Stdin: file,
		Env: []string{"OMP_THREAD_LIMIT=1"}, Timeout: time.Minute, MaxOutput: maxText,
	})
	if err != nil {
		return "", publicError(err)
	}
	return strings.TrimSpace(string(output.Stdout)), nil
}

func publicError(err error) error {
	failure, _ := errors.AsType[*proc.Error](err)
	switch {
	case failure == nil:
		return err
	case failure.Missing:
		slog.Error("Failed to start tesseract process", "error", failure.Err)
		return apperr.New(500, "OCR engine failed to start.")
	case failure.TimedOut:
		return apperr.New(504, "OCR processing timed out.")
	case errors.Is(err, proc.ErrTooMuchOutput):
		return apperr.New(502, "OCR output is too large.")
	}
	slog.Error("Tesseract failed", "error", err, "stderr", string(failure.Stderr[max(0, len(failure.Stderr)-8192):]))
	return apperr.New(422, "OCR could not process the image.")
}

// encode makes a PNG with 8 bits per channel. It only travels through a pipe,
// so compressing it would be wasted time.
func encode(decoded *picture.Picture) ([]byte, error) {
	var file bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&file, plain(decoded.Image)); err != nil {
		return nil, err
	}
	if decoded.Density == 0 {
		return file.Bytes(), nil
	}
	// Go's encoder leaves out the density, which belongs behind the header.
	const header, perMetre = 33, 1
	density := binary.BigEndian.AppendUint32([]byte("pHYs"), decoded.Density)
	density = append(binary.BigEndian.AppendUint32(density, decoded.Density), perMetre)
	chunk := append(binary.BigEndian.AppendUint32(nil, uint32(len(density)-4)), density...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(density))
	return slices.Insert(file.Bytes(), header, chunk...), nil
}

// plain converts to one of the kinds that become a PNG without a palette.
func plain(pixels image.Image) image.Image {
	switch pixels.(type) {
	case *image.Gray, *image.RGBA, *image.NRGBA:
		return pixels
	}
	var result draw.Image = image.NewNRGBA(pixels.Bounds())
	if kind, ok := pixels.(interface{ Opaque() bool }); ok && kind.Opaque() {
		result = image.NewRGBA(pixels.Bounds())
	}
	draw.Draw(result, pixels.Bounds(), pixels, pixels.Bounds().Min, draw.Src)
	return result
}
