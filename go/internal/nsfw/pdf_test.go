package nsfw

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sanxlab/hararest/go/internal/config"
	"github.com/sanxlab/hararest/go/internal/fakeweb"
)

// gallery is a page of the site with the addresses of that many images.
func gallery(title string, pages int) string {
	data := map[string]any{"title": map[string]string{"english": title}, "images": map[string]any{"pages": []any{}}}
	var images []any
	for i := range pages {
		images = append(images, map[string]any{"t": fmt.Sprintf("https://img.test/%d", i), "w": 1, "h": 1})
	}
	data["images"] = map[string]any{"pages": images}
	written, _ := json.Marshal(map[string]any{"props": map[string]any{"pageProps": map[string]any{"data": data}}})
	return `<!DOCTYPE html><html><body><p>&amp;</p><script id="__NEXT_DATA__" type="application/json">` + string(written) + `</script></body></html>`
}

// library serves a book whose images are pages.
func library(pages ...[]byte) fakeweb.Web {
	return fakeweb.Web{"cin.guru": answer(200, gallery("Sample Title", len(pages))), "img.test": func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.URL.Path[1:])
		_, _ = w.Write(pages[number])
	}}
}

// newLibrary is a service whose temporary files go to a directory of the test.
func newLibrary(t *testing.T, internet fakeweb.Web) *Service {
	t.Helper()
	directory := t.TempDir()
	t.Setenv("TMPDIR", directory)
	t.Cleanup(func() {
		if left, _ := os.ReadDir(directory); len(left) != 0 {
			t.Errorf("left behind: %v", left)
		}
	})
	return New(internet.Client(), config.Rule34{})
}

func plain(width, height int, fill color.Color) image.Image {
	picture := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(picture, picture.Rect, image.NewUniform(fill), image.Point{}, draw.Src)
	return picture
}

func asPNG(picture image.Image) []byte {
	var file bytes.Buffer
	_ = png.Encode(&file, picture)
	return file.Bytes()
}

func asJPEG(picture image.Image) []byte {
	var file bytes.Buffer
	_ = jpeg.Encode(&file, picture, &jpeg.Options{Quality: 90})
	return file.Bytes()
}

// insert puts a segment right behind the start of a JPEG.
func insert(file []byte, marker byte, content string) []byte {
	segment := append([]byte{0xff, marker}, binary.BigEndian.AppendUint16(nil, uint16(len(content)+2))...)
	return slices.Concat(file[:2], segment, []byte(content), file[2:])
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type sheet struct {
	width, height int
	colors        string
	jpeg          []byte
}

var (
	entryFormat = regexp.MustCompile(`^(\d{10}) 00000 n \n$`)
	imageFormat = regexp.MustCompile(`^<< /Type /XObject /Subtype /Image /Width (\d+) /Height (\d+) /ColorSpace /(\w+) /BitsPerComponent 8 /Filter /DCTDecode /Length (\d+) >>\nstream\n`)
	pageFormat  = regexp.MustCompile(`^<< /Type /Page /Parent 2 0 R /MediaBox \[0 0 (\d+) (\d+)\] /Contents (\d+) 0 R /Resources << /XObject << /Img (\d+) 0 R >> >> >>$`)
)

// sheets reads a PDF by its table of objects, like a viewer.
func sheets(t *testing.T, pdf []byte) []sheet {
	t.Helper()
	if !bytes.HasPrefix(pdf, []byte("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")) || !bytes.HasSuffix(pdf, []byte("\n%%EOF\n")) {
		t.Fatalf("not a PDF: %.40q", pdf)
	}
	lines := bytes.Split(pdf, []byte("\n"))
	start, err := strconv.Atoi(string(lines[len(lines)-3]))
	if err != nil {
		t.Fatal(err)
	}
	table := pdf[start:]
	var count int
	if _, err := fmt.Sscanf(string(table), "xref\n0 %d\n0000000000 65535 f ", &count); err != nil {
		t.Fatalf("%v in %.60q", err, table)
	}
	entries := table[bytes.Index(table, []byte(" f \n"))+4:]
	if want := fmt.Sprintf("trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", count, start); string(entries[20*(count-1):]) != want {
		t.Fatalf("the end is %q, want %q", entries[20*(count-1):], want)
	}
	objects := make([]string, count)
	for number := 1; number < count; number++ {
		entry := entryFormat.FindSubmatch(entries[20*(number-1) : 20*number])
		if entry == nil {
			t.Fatalf("entry %d is %q", number, entries[20*(number-1):20*number])
		}
		offset, _ := strconv.Atoi(string(entry[1]))
		content, found := strings.CutPrefix(string(pdf[offset:start]), fmt.Sprintf("%d 0 obj\n", number))
		if !found {
			t.Fatalf("no object %d at %d", number, offset)
		}
		objects[number], _, _ = strings.Cut(content, "\nendobj\n")
	}
	if objects[1] != "<< /Type /Catalog /Pages 2 0 R >>" {
		t.Errorf("the catalog is %s", objects[1])
	}
	var found []sheet
	var kids []string
	for number := 5; number < count; number += 3 {
		kids = append(kids, fmt.Sprintf("%d 0 R", number))
		page := pageFormat.FindStringSubmatch(objects[number])
		if page == nil {
			t.Fatalf("object %d is no page: %s", number, objects[number])
		}
		contents, _ := strconv.Atoi(page[3])
		picture, _ := strconv.Atoi(page[4])
		drawing := "q " + page[1] + " 0 0 " + page[2] + " 0 0 cm /Img Do Q"
		if want := fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(drawing), drawing); objects[contents] != want {
			t.Errorf("object %d is %q, want %q", contents, objects[contents], want)
		}
		header := imageFormat.FindStringSubmatch(objects[picture])
		if header == nil || header[1] != page[1] || header[2] != page[2] {
			t.Fatalf("object %d is no image of %s×%s: %.200q", picture, page[1], page[2], objects[picture])
		}
		stream, ended := strings.CutSuffix(objects[picture][len(header[0]):], "\nendstream")
		if header[4] != strconv.Itoa(len(stream)) || !ended {
			t.Errorf("object %d has %d bytes, not %s", picture, len(stream), header[4])
		}
		width, _ := strconv.Atoi(page[1])
		height, _ := strconv.Atoi(page[2])
		found = append(found, sheet{width, height, header[3], []byte(stream)})
	}
	if want := fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(kids)); objects[2] != want {
		t.Errorf("the pages are %s, want %s", objects[2], want)
	}
	return found
}

// colorAt decodes the image of a sheet.
func (s sheet) colorAt(t *testing.T, x, y int) color.RGBA {
	t.Helper()
	picture, err := jpeg.Decode(bytes.NewReader(s.jpeg))
	if err != nil || picture.Bounds() != image.Rect(0, 0, s.width, s.height) {
		t.Fatalf("a page of %d×%d has an image of %v: %v", s.width, s.height, picture, err)
	}
	return color.RGBAModel.Convert(picture.At(x, y)).(color.RGBA)
}

func near(a, b color.RGBA) bool {
	apart := func(a, b uint8) bool { return max(a, b)-min(a, b) > 4 }
	return !apart(a.R, b.R) && !apart(a.G, b.G) && !apart(a.B, b.B)
}

func TestPDF(t *testing.T) {
	colors := []color.RGBA{{0x33, 0x66, 0x99, 255}, {200, 200, 200, 255}, {255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}, {9, 9, 9, 255}}
	gray := image.NewGray(image.Rect(0, 0, 50, 30))
	draw.Draw(gray, gray.Rect, image.NewUniform(colors[1]), image.Point{}, draw.Src)
	service := newLibrary(t, library(asPNG(plain(40, 60, colors[0])), asPNG(gray), asJPEG(plain(20, 20, colors[2])),
		asPNG(plain(20, 21, colors[3])), asPNG(plain(20, 22, colors[4])), asPNG(plain(20, 23, colors[5]))))
	response := get(newSite(service), "/nhentai/pdf/123")
	if response.Code != 200 {
		t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	for name, want := range map[string]string{
		"Content-Type": "application/pdf", "Content-Length": strconv.Itoa(response.Body.Len()), "X-Page-Count": "6",
		"Content-Disposition": `attachment; filename="Sample Title.pdf"`, "Cache-Control": "public, max-age=0",
	} {
		if got := response.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	pages := sheets(t, response.Body.Bytes())
	for i, want := range []sheet{{40, 60, "DeviceRGB", nil}, {50, 30, "DeviceGray", nil}, {20, 20, "DeviceRGB", nil},
		{20, 21, "DeviceRGB", nil}, {20, 22, "DeviceRGB", nil}, {20, 23, "DeviceRGB", nil}} {
		if page := pages[i]; page.width != want.width || page.height != want.height || page.colors != want.colors || !near(page.colorAt(t, 10, 10), colors[i]) {
			t.Errorf("page %d is %d×%d in %s with %v", i, page.width, page.height, page.colors, page.colorAt(t, 10, 10))
		}
	}
}

func TestRequestsForPDF(t *testing.T) {
	var asked []string
	var headers []http.Header
	internet := library(asJPEG(plain(8, 8, color.White)))
	for host, handler := range internet {
		internet[host] = func(w http.ResponseWriter, r *http.Request) {
			asked, headers = append(asked, r.Method+" "+r.URL.String()), append(headers, r.Header)
			handler(w, r)
		}
	}
	get(newSite(newLibrary(t, internet)), "/nhentai/pdf/123")
	if !slices.Equal(asked, []string{"GET https://cin.guru/v/123", "GET https://img.test/0"}) {
		t.Fatalf("asked %q", asked)
	}
	const browser = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
	if headers[0].Get("User-Agent") != browser || headers[0].Get("Accept") != "text/html" ||
		headers[1].Get("User-Agent") != browser || headers[1].Get("Accept") != "image/webp,image/*" || headers[1].Get("Referer") != "https://cin.guru" {
		t.Errorf("sent %v", headers)
	}
}

// The files in testdata show a black, a white, a red and a blue square.
func TestKindsOfImages(t *testing.T) {
	squares := []color.RGBA{{0, 0, 0, 255}, {255, 255, 255, 255}, {254, 0, 0, 255}, {0, 0, 254, 255}}
	shades := []color.RGBA{{0, 0, 0, 255}, {255, 255, 255, 255}, {127, 127, 127, 255}, {76, 76, 76, 255}}
	pale := slices.Repeat([]color.RGBA{{128, 0, 0, 255}}, 4) // Half transparent red on black.
	for name, test := range map[string]struct {
		colors    string
		want      []color.RGBA
		unchanged bool
	}{
		"progressive.jpg":      {"DeviceRGB", squares, true},
		"gray-progressive.jpg": {"DeviceGray", shades, true},
		"cmyk.jpg":             {"DeviceRGB", squares[:2], false},
		"lossy.webp":           {"DeviceRGB", squares, false},
		"lossless.webp":        {"DeviceRGB", squares, false},
		"transparent.webp":     {"DeviceRGB", pale, false},
		"palette.png":          {"DeviceRGB", squares, false},
		"squares.gif":          {"DeviceRGB", squares, false},
	} {
		source := fixture(t, name)
		response := get(newSite(newLibrary(t, library(source))), "/nhentai/pdf/123")
		if response.Code != 200 {
			t.Errorf("%s gave %d %s", name, response.Code, response.Body)
			continue
		}
		page := sheets(t, response.Body.Bytes())[0]
		if page.colors != test.colors || bytes.Equal(page.jpeg, source) != test.unchanged {
			t.Errorf("%s became %d bytes in %s", name, len(page.jpeg), page.colors)
		}
		for i, want := range test.want {
			x, y := page.width*(1+2*(i%2))/4, page.height*(1+2*(i/2))/4
			if got := page.colorAt(t, x, y); !near(got, want) {
				t.Errorf("%s has %v in square %d, want %v", name, got, i, want)
			}
		}
	}
}

func TestJPEGsThatChange(t *testing.T) {
	purple := color.RGBA{160, 32, 240, 255}
	ordinary := asJPEG(plain(64, 64, purple))
	for name, test := range map[string]struct {
		source        []byte
		limit         int64
		width, height int
		unchanged     bool
	}{
		"ordinary":           {ordinary, maxPDFBytes, 64, 64, true},
		"with a thumbnail":   {insert(ordinary, 0xe1, string(ordinary)), maxPDFBytes, 64, 64, true},
		"with an attachment": {slices.Concat(ordinary, []byte("more"), ordinary), maxPDFBytes, 64, 64, true},
		"as wide as allowed": {asJPEG(plain(1600, 8, purple)), maxPDFBytes, 1600, 8, true},
		"too wide":           {asJPEG(plain(3200, 100, purple)), maxPDFBytes, 1600, 50, false},
		"a little too wide":  {asJPEG(plain(1601, 900, purple)), maxPDFBytes, 1600, 899, false},
		"a line":             {asJPEG(plain(5000, 1, purple)), maxPDFBytes, 1600, 1, false},
		"large for the PDF":  {insert(ordinary, 0xfe, strings.Repeat("x", 9000)), 8000, 64, 64, false},
	} {
		service := newLibrary(t, library(test.source))
		service.maxPDF = test.limit
		response := get(newSite(service), "/nhentai/pdf/123")
		if response.Code != 200 {
			t.Errorf("%s: %d %s", name, response.Code, response.Body)
			continue
		}
		page := sheets(t, response.Body.Bytes())[0]
		if page.width != test.width || page.height != test.height || bytes.Equal(page.jpeg, test.source) != test.unchanged || !near(page.colorAt(t, 4, 0), purple) {
			t.Errorf("%s: %d×%d with %d bytes and %v", name, page.width, page.height, len(page.jpeg), page.colorAt(t, 4, 0))
		}
	}

	// Without a transformation the three parts are red, green and blue. Viewers
	// do not agree on that, so such a page is encoded again.
	source := insert(ordinary, 0xee, "Adobe\x00\x64\x00\x00\x00\x00\x00")
	want, _ := jpeg.Decode(bytes.NewReader(source))
	page := sheets(t, get(newSite(newLibrary(t, library(source))), "/nhentai/pdf/123").Body.Bytes())[0]
	if bytes.Equal(page.jpeg, source) || !near(page.colorAt(t, 9, 9), color.RGBAModel.Convert(want.At(9, 9)).(color.RGBA)) {
		t.Errorf("an RGB page has %v, want %v", page.colorAt(t, 9, 9), want.At(9, 9))
	}
}

func TestShrink(t *testing.T) {
	// Columns of black and white with a gray one where they meet.
	source := image.NewRGBA(image.Rect(5, 5, 8, 11))
	draw.Draw(source, source.Rect, image.White, image.Point{}, draw.Src)
	draw.Draw(source, image.Rect(5, 5, 6, 11), image.Black, image.Point{}, draw.Src)
	draw.Draw(source, image.Rect(5, 8, 8, 11), image.Black, image.Point{}, draw.Over)
	small := shrink(source, 2)
	if small.Bounds() != image.Rect(0, 0, 2, 4) {
		t.Fatalf("bounds = %v", small.Bounds())
	}
	for y, row := range [][2]uint8{{85, 255}, {85, 255}, {0, 0}, {0, 0}} {
		for x, want := range row {
			if got := small.At(x, y); got != (color.RGBA{want, want, want, 255}) {
				t.Errorf("%d,%d is %v, want %d", x, y, got, want)
			}
		}
	}
}

func TestBrokenImages(t *testing.T) {
	const failed = "Gagal mengunduh atau mengonversi halaman galeri."
	good := asJPEG(plain(64, 64, color.White))
	huge := asJPEG(plain(8, 8, color.White))
	size := bytes.Index(huge, []byte{0xff, 0xc0}) + 5
	binary.BigEndian.PutUint16(huge[size:], 31251) // Rows of 1600 pixels: a little more than 50 million.
	binary.BigEndian.PutUint16(huge[size+2:], 1600)
	moved := func(times int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if left, _ := strconv.Atoi(r.URL.Query().Get("left")); r.URL.Path == "/0" || left > 0 {
				if r.URL.Path == "/0" {
					left = times
				}
				w.Header().Set("Location", fmt.Sprintf("/moved?left=%d", left-1))
				w.WriteHeader(302)
				return
			}
			_, _ = w.Write(good)
		}
	}
	for name, test := range map[string]struct {
		handler http.HandlerFunc
		status  int
	}{
		"good":                {answer(200, string(good)), 200},
		"three redirects":     {moved(3), 200},
		"four redirects":      {moved(4), 503},
		"redirect to nowhere": {answer(302, ""), 503},
		"redirect to nonsense": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "https://[")
			w.WriteHeader(302)
		}, 503},
		"missing":              {answer(404, string(good)), 503},
		"forbidden":            {answer(403, ""), 503},
		"broken server":        {answer(500, ""), 503},
		"empty":                {answer(200, ""), 503},
		"text":                 {answer(200, "<html>"), 503},
		"cut":                  {answer(200, string(good[:len(good)-9])), 503},
		"cut with a thumbnail": {answer(200, string(insert(good[:len(good)-9], 0xe1, string(good)))), 503},
		"cut PNG":              {answer(200, string(asPNG(plain(9, 9, color.White))[:60])), 503},
		"too many pixels":      {answer(200, string(huge)), 503},
		"too tall for a JPEG":  {answer(200, string(asPNG(plain(1, 65536, color.White)))), 503},
		"too large": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(20<<20+1))
			_, _ = w.Write(good)
		}, 503},
	} {
		internet := library(good)
		internet["img.test"] = test.handler
		response := get(newSite(newLibrary(t, internet)), "/nhentai/pdf/123")
		if response.Code != test.status || test.status != 200 && response.Body.String() != `{"status":"error","message":"`+failed+`"}` {
			t.Errorf("%s: %d %.100q", name, response.Code, response.Body)
		}
	}
	// Even one broken page of many spoils the book.
	if response := get(newSite(newLibrary(t, library(good, good, good, good, good, nil))), "/nhentai/pdf/123"); response.Code != 503 {
		t.Errorf("a book with a broken page gave %d", response.Code)
	}
}

func TestBrokenBooks(t *testing.T) {
	data := func(content string) string { return `<script id="__NEXT_DATA__">` + content + `</script>` }
	const page, missing = "Gagal mengambil halaman dari cin.guru.", "Data galeri tidak ditemukan atau kosong."
	for name, test := range map[string]struct {
		handler http.HandlerFunc
		status  int
		message string
	}{
		"404":             {answer(404, gallery("Sample", 1)), 503, page},
		"500":             {answer(500, ""), 503, page},
		"no answer":       {nil, 503, page},
		"too large":       {answer(200, gallery("Sample", 1)+strings.Repeat(" ", 2<<20)), 503, page},
		"endless":         {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/v/1", 302) }, 503, page},
		"empty":           {answer(200, ""), 503, "Struktur halaman cin.guru berubah, __NEXT_DATA__ tidak ditemukan."},
		"without data":    {answer(200, "<html><script></script></html>"), 503, "Struktur halaman cin.guru berubah, __NEXT_DATA__ tidak ditemukan."},
		"empty data":      {answer(200, data("")), 503, "Struktur halaman cin.guru berubah, __NEXT_DATA__ tidak ditemukan."},
		"broken data":     {answer(200, data(`{"props":`)), 503, "Gagal mem-parse data JSON dari cin.guru."},
		"no gallery":      {answer(200, data(`{"props":{"pageProps":{"statusCode":404}}}`)), 404, missing},
		"null":            {answer(200, data(`null`)), 404, missing},
		"list":            {answer(200, data(`[]`)), 404, missing},
		"null as gallery": {answer(200, data(`{"props":{"pageProps":{"data":null}}}`)), 404, missing},
		"text as gallery": {answer(200, data(`{"props":{"pageProps":{"data":"x"}}}`)), 404, missing},
		"no pages":        {answer(200, gallery("Sample", 0)), 404, missing},
		"pages of text":   {answer(200, data(`{"props":{"pageProps":{"data":{"images":{"pages":[5]}}}}}`)), 503, "Gagal mengunduh atau mengonversi halaman galeri."},
		"too many pages":  {answer(200, gallery("Sample", 301)), 422, "Galeri berisi 301 halaman; batas PDF 300 halaman."},
	} {
		word := "error"
		if test.status < 500 {
			word = "fail"
		}
		internet := fakeweb.Web{"img.test": func(http.ResponseWriter, *http.Request) { t.Errorf("%s: asked for an image", name) }}
		if test.handler != nil {
			internet["cin.guru"] = test.handler
		}
		response := get(newSite(newLibrary(t, internet)), "/nhentai/pdf/123")
		if want := `{"status":"` + word + `","message":"` + test.message + `"}`; response.Code != test.status || response.Body.String() != want {
			t.Errorf("%s: %d %s, want %d %s", name, response.Code, response.Body, test.status, want)
		}
	}
}

func TestLargestBook(t *testing.T) {
	pages := slices.Repeat([][]byte{asJPEG(plain(8, 8, color.White))}, 300)
	response := get(newSite(newLibrary(t, library(pages...))), "/nhentai/pdf/123")
	if response.Code != 200 || len(sheets(t, response.Body.Bytes())) != 300 {
		t.Errorf("answer = %d %.100q", response.Code, response.Body)
	}
}

func TestPDFTooLarge(t *testing.T) {
	picture := asPNG(plain(300, 300, color.White))
	service := newLibrary(t, library(picture, picture, picture, picture))
	service.maxPDF = 2000
	response := get(newSite(service), "/nhentai/pdf/123")
	if response.Code != 413 || response.Body.String() != `{"status":"fail","message":"PDF melebihi batas ukuran. Coba galeri yang lebih kecil."}` {
		t.Errorf("answer = %d %s", response.Code, response.Body)
	}
	service.maxPDF = maxPDFBytes
	if response := get(newSite(service), "/nhentai/pdf/123"); response.Code != 200 {
		t.Errorf("then %d %s", response.Code, response.Body)
	}
}

func TestFileNames(t *testing.T) {
	for title, want := range map[string]string{
		"Judul: Uji/Coba":                        "Judul UjiCoba",
		`"Uji" & <b>Coba</b> \ (v1.2_x) [a-b]`:   "Uji  bCobab  v1.2_x a-b",
		" Contoh\u00a0judul\u3000\t\r\nlengkap ": "Contoh judul    lengkap",
		"例え 🎵":                                   "nhentai-123",
		"":                                       "nhentai-123",
		strings.Repeat("x", 99) + " yz":          strings.Repeat("x", 99) + " ",
	} {
		internet := library(asJPEG(plain(8, 8, color.White)))
		internet["cin.guru"] = answer(200, gallery(title, 1))
		response := get(newSite(newLibrary(t, internet)), "/nhentai/pdf/123")
		if got := response.Header().Get("Content-Disposition"); got != `attachment; filename="`+want+`.pdf"` {
			t.Errorf("%q became %s, want %q", title, got, want)
		}
	}

	pretty := strings.Replace(gallery("Long", 1), `"english":"Long"`, `"english":"Long","pretty":"Short"`, 1)
	internet := library(asJPEG(plain(8, 8, color.White)))
	for page, want := range map[string]string{
		pretty: "Short", strings.Replace(pretty, `"Short"`, `null`, 1): "Long", strings.Replace(pretty, `"title"`, `"other"`, 1): "nhentai-123",
	} {
		internet["cin.guru"] = answer(200, page)
		if got := get(newSite(newLibrary(t, internet)), "/nhentai/pdf/123").Header().Get("Content-Disposition"); got != `attachment; filename="`+want+`.pdf"` {
			t.Errorf("%s gave %s", page, got)
		}
	}
}

// waiting is a library that needs a second for each image.
func waiting(pages int, delay time.Duration) (internet fakeweb.Web, asked *atomic.Int32) {
	picture := asJPEG(plain(8, 8, color.White))
	asked = new(atomic.Int32)
	return fakeweb.Web{"cin.guru": answer(200, gallery("Sample", pages)), "img.test": func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		time.Sleep(delay)
		_, _ = w.Write(picture)
	}}, asked
}

func TestDownloadsInParallel(t *testing.T) {
	internet, asked := waiting(10, time.Second)
	service := newLibrary(t, internet)
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		if response := get(newSite(service), "/nhentai/pdf/123"); response.Code != 200 || time.Since(started) != 3*time.Second || asked.Load() != 10 {
			t.Errorf("%d after %s and %d requests", response.Code, time.Since(started), asked.Load())
		}
	})
}

func TestTimeouts(t *testing.T) {
	slow := func(http.ResponseWriter, *http.Request) { time.Sleep(time.Hour) }
	images, asked := waiting(4, time.Hour)
	long, many := waiting(300, 29*time.Second)
	for name, test := range map[string]struct {
		internet fakeweb.Web
		took     time.Duration
	}{
		"page":   {fakeweb.Web{"cin.guru": slow}, 20 * time.Second},
		"images": {images, 30 * time.Second},
		"book":   {long, 10 * time.Minute},
	} {
		service := newLibrary(t, test.internet)
		synctest.Test(t, func(t *testing.T) {
			started := time.Now()
			if response := get(newSite(service), "/nhentai/pdf/123"); response.Code != 503 || time.Since(started) != test.took {
				t.Errorf("%s: %d after %s", name, response.Code, time.Since(started))
			}
			time.Sleep(2 * time.Hour) // Lets the handlers end.
		})
	}
	if asked.Load() != 4 || many.Load() != 84 {
		t.Errorf("asked %d and %d times", asked.Load(), many.Load())
	}
}

func TestClientLeaves(t *testing.T) {
	internet, asked := waiting(12, time.Second)
	service := newLibrary(t, internet)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		started := time.Now()
		newSite(service).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "GET", "/api/nsfw/nhentai/pdf/123", nil))
		if took := time.Since(started); took != 500*time.Millisecond {
			t.Errorf("stopped after %s", took)
		}
		time.Sleep(time.Minute)
	})
	if asked.Load() != 4 {
		t.Errorf("asked for %d images", asked.Load())
	}
}

func TestOnePDFAtATime(t *testing.T) {
	internet, _ := waiting(1, time.Second)
	service := newLibrary(t, internet)
	synctest.Test(t, func(t *testing.T) {
		first := make(chan int)
		go func() { first <- get(newSite(service), "/nhentai/pdf/123").Code }()
		synctest.Wait()
		response := get(newSite(service), "/nhentai/pdf/456")
		if response.Code != 503 || response.Body.String() != `{"status":"error","message":"Pembuat PDF sedang dipakai. Coba lagi sebentar lagi."}` {
			t.Errorf("a second PDF gave %d %.100q", response.Code, response.Body)
		}
		if status := <-first; status != 200 {
			t.Errorf("the first PDF gave %d", status)
		}
		if response := get(newSite(service), "/nhentai/pdf/456"); response.Code != 200 {
			t.Errorf("a third PDF gave %d %s", response.Code, response.Body)
		}
	})
}

func TestFailureStopsTheOthers(t *testing.T) {
	var stopped atomic.Int32
	internet := fakeweb.Web{"cin.guru": answer(200, gallery("Sample", 4)), "img.test": func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/2" {
			w.WriteHeader(404)
			return
		}
		<-r.Context().Done()
		stopped.Add(1)
	}}
	service := newLibrary(t, internet)
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		if response := get(newSite(service), "/nhentai/pdf/123"); response.Code != 503 || time.Since(started) != 0 {
			t.Errorf("%d after %s", response.Code, time.Since(started))
		}
		synctest.Wait()
	})
	if stopped.Load() != 3 {
		t.Errorf("%d of 3 downloads were stopped", stopped.Load())
	}
}
