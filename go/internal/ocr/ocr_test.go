package ocr

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/picture"
	"github.com/sanxlab/hararest/go/internal/proc"
	"github.com/sanxlab/hararest/go/internal/web"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// install puts a shell script in the place of Tesseract. It runs in the
// returned folder, where it finds what it was sent in the file "sent".
func install(t *testing.T, script string) (folder string) {
	folder = t.TempDir()
	program := "#!/bin/sh\ncd " + folder + "\ncat > sent\necho run >> runs\n" + script
	if err := os.WriteFile(filepath.Join(folder, "tesseract"), []byte(program), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", folder+":"+os.Getenv("PATH"))
	return folder
}

func handler() http.Handler {
	return web.NewServer(web.Group{Prefix: "/api/ocr", Use: []web.Middleware{web.JSONBody, web.ImageBody(15 << 20)}, Routes: New().Routes()})
}

func send(server http.Handler, contentType string, body []byte) *httptest.ResponseRecorder {
	request := httptest.NewRequest("POST", "/api/ocr", bytes.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	return recorder
}

func expect(t *testing.T, answer *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if answer.Code != status || strings.TrimSpace(answer.Body.String()) != body {
		t.Errorf("got %d %s\nwant %d %s", answer.Code, answer.Body, status, body)
	}
}

func failure(status int, message string) string {
	return fmt.Sprintf(`{"status":%q,"message":%q}`, map[bool]string{true: "error", false: "fail"}[status >= 500], message)
}

func fill(pixels interface {
	image.Image
	Set(x, y int, c color.Color)
}, c color.Color) image.Image {
	for y := range pixels.Bounds().Dy() {
		for x := range pixels.Bounds().Dx() {
			pixels.Set(x, y, c)
		}
	}
	return pixels
}

func pngOf(pixels image.Image) []byte {
	var file bytes.Buffer
	_ = (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&file, pixels)
	return file.Bytes()
}

func jpegOf(pixels image.Image) []byte {
	var file bytes.Buffer
	_ = jpeg.Encode(&file, pixels, nil)
	return file.Bytes()
}

var small = image.Rect(0, 0, 6, 4)

func TestReadsText(t *testing.T) {
	t.Setenv("BOT_API_KEY", "secret")
	install(t, `printf '\n  %s|%s|%s \303\251 <b>\n\n\f' "$*" "$OMP_THREAD_LIMIT" "$BOT_API_KEY"; echo ignored >&2`)
	expect(t, send(handler(), "image/png", pngOf(fill(image.NewRGBA(small), color.White))), 200,
		`{"status":"success","data":{"text":"- stdout -l ind+eng|1| é <b>"}}`)
}

// Tesseract weighs colours, transparency and density, so all have to arrive.
func TestSendsThePictureAsPNG(t *testing.T) {
	folder := install(t, "echo read")
	reddish := color.NRGBA{200, 40, 0, 255}
	webp, _ := base64.StdEncoding.DecodeString("UklGRhwAAABXRUJQVlA4TA8AAAAvBcAAAAcQ/Y/+ByKi/wEA")
	for _, test := range []struct {
		name, contentType string
		body              []byte
		pixel             color.Color
		density           uint32
	}{
		{"PNG", "image/png", pngOf(fill(image.NewRGBA(small), reddish)), color.RGBA{200, 40, 0, 255}, 2835},
		{"see-through PNG", "IMAGE/PNG; a=b", pngOf(fill(image.NewNRGBA(small), color.NRGBA{200, 40, 0, 100})), color.NRGBA{200, 40, 0, 100}, 2835},
		{"16-bit PNG", "image/png", pngOf(fill(image.NewNRGBA64(small), color.NRGBA64{0x1234, 0x5678, 0x9abc, 0x8000})), color.NRGBA{0x12, 0x56, 0x9a, 0x80}, 2835},
		{"PNG with a palette", "image/png", pngOf(fill(image.NewPaletted(small, color.Palette{color.Black, reddish}), reddish)), color.RGBA{200, 40, 0, 255}, 2835},
		{"grey PNG", "image/png", pngOf(fill(image.NewGray(small), color.Gray{77})), color.Gray{77}, 2835},
		{"WebP", "image/webp", webp, color.RGBA{255, 0, 0, 255}, 0},
		{"grey JPEG under a wrong name", "image/webp", jpegOf(fill(image.NewGray(small), color.Gray{128})), color.Gray{128}, 2835},
	} {
		answer := send(handler(), test.contentType, test.body)
		expect(t, answer, 200, `{"status":"success","data":{"text":"read"}}`)
		sent, _ := os.ReadFile(filepath.Join(folder, "sent"))
		pixels, err := png.Decode(bytes.NewReader(sent))
		if err != nil || pixels.Bounds() != small || pixels.At(5, 3) != test.pixel {
			t.Errorf("%s: %v, sent %v", test.name, err, pixels)
			continue
		}
		var density uint32
		if at := bytes.Index(sent, []byte("pHYs")); at > 0 {
			density = binary.BigEndian.Uint32(sent[at+8:])
		}
		if density != test.density {
			t.Errorf("%s: density %d, want %d", test.name, density, test.density)
		}
	}
}

func TestRefusesBeforeTesseractStarts(t *testing.T) {
	folder := install(t, "echo read")
	const missing, invalid = "No image buffer provided in request body.", "OCR image is invalid or exceeds the pixel limit."
	picture := pngOf(fill(image.NewRGBA(small), color.White))
	for _, test := range []struct {
		name, contentType string
		body              []byte
		status            int
		message           string
	}{
		{"nothing", "", nil, 400, missing},
		{"empty picture", "image/png", nil, 400, missing},
		{"unknown type", "text/plain", picture, 400, missing},
		{"JSON", "application/json", []byte(`{"url":"http://a.example/"}`), 400, missing},
		{"text", "image/png", []byte("not a picture"), 422, invalid},
		{"cut", "image/png", picture[:60], 422, invalid},
		{"SVG", "image/png", []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`), 422, "OCR images must be PNG, JPEG, or WebP."},
		{"too many pixels", "image/png", pngOf(image.NewGray(image.Rect(0, 0, 4001, 4000))), 422, invalid},
	} {
		answer := send(handler(), test.contentType, test.body)
		if want := failure(test.status, test.message); answer.Code != test.status || strings.TrimSpace(answer.Body.String()) != want {
			t.Errorf("%s: got %d %s", test.name, answer.Code, answer.Body)
		}
	}
	if _, err := os.Stat(filepath.Join(folder, "runs")); err == nil {
		t.Error("Tesseract was started")
	}
}

func TestFailuresOfTesseract(t *testing.T) {
	picture := pngOf(fill(image.NewRGBA(small), color.White))
	var log bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(slog.New(slog.DiscardHandler))

	install(t, "echo partial; echo no such language >&2; exit 1")
	expect(t, send(handler(), "image/png", picture), 422, failure(422, "OCR could not process the image."))
	if !strings.Contains(log.String(), `msg="Tesseract failed" error="program failed: exit status 1" stderr="no such language\n"`) {
		t.Errorf("logged %s", log.String())
	}
	install(t, "head -c 6000000 /dev/zero")
	expect(t, send(handler(), "image/png", picture), 503, failure(503, "OCR output is too large."))
	t.Setenv("PATH", t.TempDir())
	expect(t, send(handler(), "image/png", picture), 500, failure(500, "Internal Server Error"))
	if !strings.Contains(log.String(), `msg="Failed to start tesseract process"`) {
		t.Errorf("logged %s", log.String())
	}
	if err := publicError(&proc.Error{Err: errors.New("deadline"), TimedOut: true}); apperr.Status(err) != 504 || err.Error() != "OCR processing timed out." {
		t.Errorf("a hanging program gives %d %v", apperr.Status(err), err)
	}
}

func TestReadsTwoPicturesAtOnce(t *testing.T) {
	folder := install(t, "while [ ! -e go ]; do sleep 0.01; done; echo read")
	picture := pngOf(fill(image.NewRGBA(small), color.White))
	server, answers := handler(), make(chan *httptest.ResponseRecorder)
	for range 2 {
		go func() { answers <- send(server, "image/png", picture) }()
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if runs, _ := os.ReadFile(filepath.Join(folder, "runs")); strings.Count(string(runs), "run") == 2 {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("two programs never ran at once")
		}
	}
	expect(t, send(server, "image/png", picture), 503, failure(503, "OCR engine is busy. Try again shortly."))
	_ = os.WriteFile(filepath.Join(folder, "go"), nil, 0o600)
	for range 2 {
		expect(t, <-answers, 200, `{"status":"success","data":{"text":"read"}}`)
	}
	var answer struct{ Data struct{ Text string } }
	if _ = json.Unmarshal(send(server, "image/png", picture).Body.Bytes(), &answer); answer.Data.Text != "read" {
		t.Error("the places were not given back")
	}
}

// Tesseract reads its input byte by byte, which takes longer than compressing.
func TestSendsLittle(t *testing.T) {
	pixels := image.NewRGBA(image.Rect(0, 0, 1000, 500))
	file, err := encode(&picture.Picture{Image: pixels})
	if err != nil {
		t.Fatal(err)
	}
	if len(file) > len(pixels.Pix)/20 {
		t.Errorf("an empty picture of %d bytes became a file of %d", len(pixels.Pix), len(file))
	}
}
