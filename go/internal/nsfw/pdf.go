package nsfw

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/jobs"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

const (
	bookSite      = "https://cin.guru"
	maxPages      = 300
	maxImageBytes = 20 << 20
	maxPDFBytes   = 200 << 20
	maxRedirects  = 3
	// Images that are downloaded, and held in memory, together.
	batchSize  = 4
	pdfTimeout = 10 * time.Minute
)

func (s *Service) getPDF(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !galleryID.MatchString(id) {
		return apperr.New(400, `Path parameter "id" harus berupa angka positif.`)
	}
	found, path, err := s.makePDF(r.Context(), id)
	if err != nil {
		return err
	}
	defer os.Remove(path)
	w.Header().Set("Cache-Control", "public, max-age=0")
	w.Header().Set("X-Page-Count", strconv.Itoa(len(found.images)))
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(pdfTimeout))
	return jobs.SendFile(w, r, path, "application/pdf", fileName(found.title, id))
}

var unsafeInName = regexp.MustCompile(`[^\w .-]`)

func fileName(title, id string) string {
	name := strings.Map(func(char rune) rune {
		if unicode.IsSpace(char) {
			return ' '
		}
		return char
	}, title)
	name = strings.TrimSpace(unsafeInName.ReplaceAllString(name, ""))
	return cmp.Or(name[:min(len(name), 100)], "nhentai-"+id) + ".pdf"
}

// makePDF writes a book to a temporary file, which the caller must remove.
func (s *Service) makePDF(ctx context.Context, id string) (found book, path string, err error) {
	if !s.building.TryLock() {
		return book{}, "", apperr.New(503, "Pembuat PDF sedang dipakai. Coba lagi sebentar lagi.")
	}
	defer s.building.Unlock()
	limited, cancel := context.WithTimeout(ctx, pdfTimeout)
	defer cancel()

	if found, err = s.findBook(limited, id); err != nil {
		return book{}, "", err
	}
	if count := len(found.images); count > maxPages {
		return book{}, "", apperr.Newf(422, "Galeri berisi %d halaman; batas PDF %d halaman.", count, maxPages)
	}
	file, err := os.CreateTemp("", "nhentai-*.pdf")
	if err != nil {
		return book{}, "", err
	}
	slog.Info("Building a PDF", "gallery", id, "pages", len(found.images))
	err = errors.Join(s.writeBook(limited, file, found.images), file.Close())
	if err == nil {
		return found, file.Name(), nil
	}
	_ = os.Remove(file.Name())
	switch {
	case errors.Is(err, errTooLarge):
		return book{}, "", errTooLarge
	case ctx.Err() != nil:
		return book{}, "", apperr.New(499, "Pembuatan PDF dibatalkan.")
	}
	slog.Error("Could not download or convert a page", "gallery", id)
	return book{}, "", apperr.New(502, "Gagal mengunduh atau mengonversi halaman galeri.")
}

func (s *Service) writeBook(ctx context.Context, file *os.File, images []string) error {
	document := newDocument(file, s.maxPDF)
	for batch := range slices.Chunk(images, batchSize) {
		sources, err := s.downloadAll(ctx, batch)
		if err != nil {
			return err
		}
		for _, source := range sources {
			page, err := toPage(source, s.maxPDF/int64(len(images)))
			if err != nil {
				return err
			}
			if err := document.add(page); err != nil {
				return err
			}
		}
	}
	return document.finish()
}

// downloadAll fetches images side by side. The first failure ends them all.
func (s *Service) downloadAll(ctx context.Context, addresses []string) ([][]byte, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	images := make([][]byte, len(addresses))
	var downloads sync.WaitGroup
	for i, address := range addresses {
		downloads.Go(func() {
			var err error
			if images[i], err = s.download(ctx, netguard.Request{
				URL: address, Timeout: 30 * time.Second, MaxBytes: maxImageBytes,
				Header: map[string]string{"User-Agent": userAgent, "Accept": "image/webp,image/*", "Referer": bookSite},
			}); err != nil {
				cancel(err)
			}
		})
	}
	downloads.Wait()
	return images, context.Cause(ctx)
}

// download follows a few redirects. The time limit is for all steps together.
func (s *Service) download(ctx context.Context, request netguard.Request) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()
	for range 1 + maxRedirects {
		response, err := s.client.Do(ctx, request)
		if err == nil {
			return response.Body, nil
		}
		moved, ok := errors.AsType[*netguard.StatusError](err)
		if !ok || moved.Status >= 400 || moved.Header.Get("Location") == "" {
			return nil, err
		}
		next, err := moved.URL.Parse(moved.Header.Get("Location"))
		if err != nil {
			return nil, err
		}
		request.URL = next.String()
	}
	return nil, errors.New("too many redirects")
}

// book is a gallery: its title and the addresses of its images.
type book struct {
	title  string
	images []string
}

// findBook reads the data that the site puts into a page for its own scripts.
func (s *Service) findBook(ctx context.Context, id string) (book, error) {
	page, err := s.download(ctx, netguard.Request{
		URL: bookSite + "/v/" + id, Timeout: 20 * time.Second, MaxBytes: 2 << 20,
		Header: map[string]string{"User-Agent": userAgent, "Accept": "text/html"},
	})
	if err != nil {
		slog.Error("Could not get a gallery from cin.guru", "gallery", id)
		return book{}, apperr.New(502, "Gagal mengambil halaman dari cin.guru.")
	}
	script := ""
	if document, err := goquery.NewDocumentFromReader(bytes.NewReader(page)); err == nil {
		script = document.Find("#__NEXT_DATA__").First().Text()
	}
	if script == "" {
		return book{}, apperr.New(502, "Struktur halaman cin.guru berubah, __NEXT_DATA__ tidak ditemukan.")
	}
	var data struct {
		Props struct {
			PageProps struct {
				Data struct {
					Title  struct{ English, Pretty string }
					Images struct {
						Pages []struct {
							Address string `json:"t"`
						}
					}
				}
			}
		}
	}
	// Parts of another type count as missing.
	if err := json.Unmarshal([]byte(script), &data); err != nil && !json.Valid([]byte(script)) {
		return book{}, apperr.New(502, "Gagal mem-parse data JSON dari cin.guru.")
	}
	gallery := data.Props.PageProps.Data
	if len(gallery.Images.Pages) == 0 {
		return book{}, apperr.New(404, "Data galeri tidak ditemukan atau kosong.")
	}
	found := book{title: cmp.Or(gallery.Title.Pretty, gallery.Title.English)}
	for _, page := range gallery.Images.Pages {
		found.images = append(found.images, page.Address)
	}
	return found, nil
}
