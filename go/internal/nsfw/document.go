package nsfw

import (
	"fmt"
	"io"
	"strings"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

var errTooLarge = apperr.New(413, "PDF melebihi batas ukuran. Coba galeri yang lebih kecil.")

// document writes a PDF. Each page goes to the file as soon as it is added, so
// memory never holds a whole book. Object 1 is the catalog and object 2 the
// list of pages. Three objects follow for each page: its image, the drawing
// that shows it, and the page itself.
type document struct {
	file    io.Writer
	limit   int64
	size    int64
	offsets []int64 // Where object i+1 starts.
	err     error   // The first failure. Nothing is written after it.
}

func newDocument(file io.Writer, limit int64) *document {
	d := &document{file: file, limit: limit, offsets: make([]int64, 2)}
	d.print("%%PDF-1.4\n%%\xe2\xe3\xcf\xd3\n")
	return d
}

func (d *document) add(page page) error {
	image := len(d.offsets) + 1
	d.offsets = append(d.offsets, 0, 0, 0)
	d.object(image, "<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /%s /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>\nstream\n%s\nendstream",
		page.width, page.height, page.colors, len(page.jpeg), page.jpeg)
	drawing := fmt.Sprintf("q %d 0 0 %d 0 0 cm /Img Do Q", page.width, page.height)
	d.object(image+1, "<< /Length %d >>\nstream\n%s\nendstream", len(drawing), drawing)
	d.object(image+2, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Contents %d 0 R /Resources << /XObject << /Img %d 0 R >> >> >>",
		page.width, page.height, image+1, image)
	return d.err
}

func (d *document) finish() error {
	var pages []string
	for number := 5; number <= len(d.offsets); number += 3 {
		pages = append(pages, fmt.Sprintf("%d 0 R", number))
	}
	d.object(1, "<< /Type /Catalog /Pages 2 0 R >>")
	d.object(2, "<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(pages, " "), len(pages))
	table := d.size
	d.print("xref\n0 %d\n0000000000 65535 f \n", len(d.offsets)+1)
	for _, offset := range d.offsets {
		d.print("%010d 00000 n \n", offset)
	}
	d.print("trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(d.offsets)+1, table)
	return d.err
}

func (d *document) object(number int, format string, args ...any) {
	d.offsets[number-1] = d.size
	d.print("%d 0 obj\n", number)
	d.print(format, args...)
	d.print("\nendobj\n")
}

func (d *document) print(format string, args ...any) {
	content := fmt.Appendf(nil, format, args...)
	d.size += int64(len(content))
	if d.err == nil && d.size > d.limit {
		d.err = errTooLarge
	}
	if d.err == nil {
		_, d.err = d.file.Write(content)
	}
}
