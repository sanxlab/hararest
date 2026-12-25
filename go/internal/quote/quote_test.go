//go:build cgo

package quote

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/web"
)

func newService(internet fakeweb.Web) *Service {
	return &Service{client: internet.Client(), assets: assets, emojis: emojis, turns: limiter.New(1, 8, timeout)}
}

func serve(data []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.Write(data) }
}

// request sends a payload through the routes, like the bot does.
func request(t *testing.T, s *Service, path, body string) (status int, answer struct {
	OK      bool
	Message string
	Result  result
}) {
	t.Helper()
	server := web.NewServer(web.Group{Prefix: "/api/quote", Use: []web.Middleware{web.JSONBody}, Routes: s.Routes()})
	r := httptest.NewRequest("POST", "/api/quote"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.ServeHTTP(w, r)
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%v in %.200q", err, w.Body)
	}
	return w.Code, answer
}

func decode(t *testing.T, r *result) (image.Image, string) {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(r.Image)
	if err != nil {
		t.Fatal(err)
	}
	picture, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if size := picture.Bounds().Size(); size.X != r.Width || size.Y != r.Height {
		t.Errorf("the picture is %v, the answer says %d × %d", size, r.Width, r.Height)
	}
	return picture, format
}

func encoded(t *testing.T, width, height int, fill color.Color) (asPNG, asJPEG []byte) {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(picture, picture.Rect, image.NewUniform(fill), image.Point{}, draw.Src)
	var a, b bytes.Buffer
	if png.Encode(&a, picture) != nil || jpeg.Encode(&b, picture, nil) != nil {
		t.Fatal("cannot encode the test picture")
	}
	return a.Bytes(), b.Bytes()
}

// testdata/node holds pictures of the Node version, almost without loss.
func TestLooksLikeNode(t *testing.T) {
	needsFonts(t)
	data, err := os.ReadFile("testdata/node/samples.json")
	if err != nil {
		t.Fatal(err)
	}
	photo, err := os.ReadFile("testdata/node/photo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	var samples map[string]json.RawMessage
	if err := json.Unmarshal(data, &samples); err != nil {
		t.Fatal(err)
	}
	s := newService(fakeweb.Web{"img.test": serve(photo)})
	for name, body := range samples {
		t.Run(name, func(t *testing.T) {
			file, err := os.Open("testdata/node/" + name + ".webp")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			want, _, err := image.Decode(file)
			if err != nil {
				t.Fatal(err)
			}
			p, err := parse(body)
			if err != nil {
				t.Fatal(err)
			}
			r, err := s.render(t.Context(), p)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := decode(t, r)
			if got.Bounds() != want.Bounds() {
				t.Fatalf("%v, want %v", got.Bounds(), want.Bounds())
			}
			if off := difference(got, want); off > 1.5 {
				t.Errorf("the pictures differ by %.2f of 255 per pixel", off)
			}
		})
	}
}

// difference is the mean distance of two pictures over all pixels.
func difference(a, b image.Image) float64 {
	sum, size := 0.0, a.Bounds().Size()
	for y := range size.Y {
		for x := range size.X {
			r, g, b1, a1 := a.At(x, y).RGBA()
			r2, g2, b2, a2 := b.At(x, y).RGBA()
			most := 0.0
			for _, pair := range [][2]uint32{{r, r2}, {g, g2}, {b1, b2}, {a1, a2}} {
				most = max(most, math.Abs(float64(pair[0])-float64(pair[1])))
			}
			sum += most / 257
		}
	}
	return sum / float64(size.X*size.Y)
}

func TestAnswer(t *testing.T) {
	s := newService(nil)
	for _, path := range []string{"", "/generate"} {
		status, answer := request(t, s, path, `{"type":"quote","format":"png","backgroundColor":"#FFFFFF","width":512,"height":512,"scale":2,
			"messages":[{"avatar":true,"from":{"id":123,"name":"Kotonehara","photo":{"url":""}},"text":"Halo dunia 👋","entities":null}]}`)
		if status != 200 || !answer.OK || answer.Result.Type != "quote" || answer.Result.Width != 512 || answer.Result.Height > 512 {
			t.Fatalf("%q: %d, %+v", path, status, answer)
		}
		if _, format := decode(t, &answer.Result); format != "png" {
			t.Errorf("format %q", format)
		}
	}
	if status, answer := request(t, s, "", `{"messages":[]}`); status != 400 || answer.Message != "Invalid quote payload: Too small: expected array to have >=1 items" {
		t.Errorf("%d %q", status, answer.Message)
	}
}

func TestTallQuotesStayPictures(t *testing.T) {
	needsFonts(t)
	message := `{"from":{"id":%,"name":"A"},"text":"` + strings.Repeat("Banyak kata supaya tinggi. ", 14) + `"}`
	var messages []string
	for _, id := range []string{"1", "2", "3", "4"} {
		messages = append(messages, strings.Replace(message, "%", id, 1))
	}
	status, answer := request(t, newService(nil), "", `{"format":"webp","messages":[`+strings.Join(messages, ",")+`]}`)
	if status != 200 || answer.Result.Type != "png" || answer.Result.Height <= maxHeight {
		t.Fatalf("%d %s %d × %d", status, answer.Result.Type, answer.Result.Width, answer.Result.Height)
	}
	if _, format := decode(t, &answer.Result); format != "png" {
		t.Errorf("format %q", format)
	}
}

func TestPhotos(t *testing.T) {
	smallPNG, _ := encoded(t, 100, 100, color.RGBA{0, 204, 255, 255})
	_, largeJPEG := encoded(t, 3000, 1500, color.RGBA{255, 0, 0, 255})
	_, hugeJPEG := encoded(t, 4100, 4000, color.White)
	redirect := func(target string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target, http.StatusFound) }
	}
	internet := fakeweb.Web{
		"small.test": serve(smallPNG), "large.test": serve(largeJPEG), "huge.test": serve(hugeJPEG),
		"svg.test":   serve([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"/>`)),
		"text.test":  serve([]byte("Not Found")),
		"heavy.test": serve(make([]byte, 5<<20+1)),
		"moved.test": redirect("https://small.test/photo"), "inside.test": redirect("http://localhost/secret"),
		"gone.test": http.NotFound,
	}
	s := newService(internet)
	s.client.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "localhost" {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
	}
	const refused, unreadable = "Quote images must be PNG, JPEG, WebP, or GIF.", "Unable to load or render quote images."
	for _, c := range []struct {
		host                  string
		mediaStatus, asAvatar int
		problem               string
	}{
		{"small.test", 200, 200, ""},
		{"large.test", 200, 200, ""},
		{"moved.test", 200, 200, ""},
		{"huge.test", 503, 200, unreadable},
		{"text.test", 503, 200, unreadable},
		{"heavy.test", 503, 200, unreadable},
		{"gone.test", 503, 200, unreadable},
		{"svg.test", 400, 400, refused},
		{"inside.test", 403, 403, ""},
		{"localhost", 403, 403, ""},
	} {
		address := `{"url":"https://` + c.host + `/photo"}`
		status, answer := request(t, s, "", `{"messages":[{"from":{"id":1,"name":"A"},"media":`+address+`}]}`)
		if status != c.mediaStatus || c.problem != "" && answer.Message != c.problem {
			t.Errorf("%s as media: %d %q", c.host, status, answer.Message)
		}
		status, answer = request(t, s, "", `{"messages":[{"from":{"id":1,"name":"A","photo":`+address+`},"text":"a"}]}`)
		if status != c.asAvatar {
			t.Errorf("%s as avatar: %d %q", c.host, status, answer.Message)
		}
	}

	_, answer := request(t, s, "", `{"format":"webp","messages":[{"from":{"id":1,"name":"A"},"media":{"url":"https://large.test/a"}}]}`)
	picture, format := decode(t, &answer.Result)
	if format != "webp" {
		t.Errorf("format %q", format)
	}
	if r, g, _, a := picture.At(answer.Result.Width/2, 60).RGBA(); r>>8 < 250 || g>>8 > 5 || a>>8 != 255 {
		t.Errorf("the photo is not red: %d %d %d", r>>8, g>>8, a>>8)
	}
}

// Phones store photos as the sensor saw them and add how to turn them.
func TestPhotosStandUpright(t *testing.T) {
	picture := image.NewRGBA(image.Rect(0, 0, 400, 200))
	draw.Draw(picture, picture.Rect, image.NewUniform(color.RGBA{0, 0, 255, 255}), image.Point{}, draw.Src)
	draw.Draw(picture, image.Rect(0, 0, 200, 200), image.NewUniform(color.RGBA{255, 0, 0, 255}), image.Point{}, draw.Src)
	var file bytes.Buffer
	if err := jpeg.Encode(&file, picture, nil); err != nil {
		t.Fatal(err)
	}
	// Orientation 6: the left side belongs at the top.
	const exif = "\xff\xe1\x00\x22Exif\x00\x00MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00"
	photo := slices.Insert(file.Bytes(), 2, []byte(exif)...)
	_, answer := request(t, newService(fakeweb.Web{"img.test": serve(photo)}), "", `{"messages":[{"from":{"id":1,"name":"A"},"media":{"url":"https://img.test/a"}}]}`)
	quote, _ := decode(t, &answer.Result)
	column := func(share float64) string {
		r, _, b, _ := quote.At(answer.Result.Width*2/3, int(share*float64(answer.Result.Height))).RGBA()
		return fmt.Sprint(r>>8 > 200, b>>8 > 200)
	}
	if top, bottom := column(.35), column(.75); answer.Result.Height <= answer.Result.Width || top != "true false" || bottom != "false true" {
		t.Errorf("%d × %d with red and blue %s at the top, %s at the bottom", answer.Result.Width, answer.Result.Height, top, bottom)
	}
}

// An emoji at the end of a name is common, and white it is not recognizable.
func TestAvatarShowsEmojisInColour(t *testing.T) {
	needsFonts(t)
	_, answer := request(t, newService(nil), "", `{"messages":[{"from":{"id":4,"name":"😎"},"text":"a"}]}`)
	picture, _ := decode(t, &answer.Result)
	yellow := 0
	for y := range answer.Result.Height {
		for x := range 60 {
			if r, g, b, _ := picture.At(x, y).RGBA(); r>>8 > 200 && g>>8 > 140 && b>>8 < 110 {
				yellow++
			}
		}
	}
	if yellow < 200 {
		t.Errorf("%d yellow pixels", yellow)
	}
}

func TestQuotesTakeTurns(t *testing.T) {
	s := newService(nil)
	s.turns = limiter.New(1, 0, time.Second)
	release, started := make(chan struct{}), make(chan struct{})
	go s.turns.Do(context.Background(), func() error { close(started); <-release; return nil })
	<-started
	const body = `{"messages":[{"from":{"id":1,"name":"A"},"text":"a"}]}`
	if status, answer := request(t, s, "", body); status != 503 || answer.Message != "Quote renderer is busy. Try again shortly." {
		t.Errorf("%d %q", status, answer.Message)
	}
	close(release)
	for range 100 {
		if active, _ := s.turns.Stats(); active == 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if status, answer := request(t, s, "", body); status != 200 {
		t.Errorf("%d %q", status, answer.Message)
	}

	p, err := parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	late, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	if _, err := s.render(late, p); apperr.Status(err) != 504 {
		t.Errorf("after the deadline: %v", err)
	}
}

func TestWorksWithoutAssets(t *testing.T) {
	s := New(fakeweb.Web{}.Client(), filepath.Join(t.TempDir(), "missing"))
	for _, kind := range []string{"quote", "image", "stories"} {
		status, answer := request(t, s, "", `{"type":"`+kind+`","messages":[{"from":{"id":1,"name":"A"},"text":"Halo 👋"}]}`)
		if status != 200 {
			t.Errorf("%s: %d %q", kind, status, answer.Message)
		}
	}
}
