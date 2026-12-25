package jobs

import (
	"net/http"
	"os"
	"regexp"
	"strconv"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/web"
)

var idFormat = regexp.MustCompile(`^[a-f0-9]{48}$`)

// Routes are the endpoints for polling a job and fetching its file.
func (s *Service) Routes() []web.Route {
	return []web.Route{
		{Method: "GET", Path: "/{id}", Handler: private(s.status)},
		{Method: "GET", Path: "/{id}/file", Handler: private(s.file)},
	}
}

func private(next web.Handler) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if !idFormat.MatchString(r.PathValue("id")) {
			return apperr.New(410, "Job tidak ditemukan atau sudah kedaluwarsa.")
		}
		return next(w, r)
	}
}

func (s *Service) status(w http.ResponseWriter, r *http.Request) error {
	job, err := s.Get(r.PathValue("id"))
	if err != nil {
		return err
	}
	w.Header().Set("Retry-After", "3")
	return web.Success(w, r, job)
}

// Accepted answers a request that started a job. A download says to come back
// after 3 s even while it waits; the other lanes say what the job itself says.
func Accepted(w http.ResponseWriter, r *http.Request, lane Lane, job Snapshot) error {
	retry := "3"
	if lane != Media {
		retry = strconv.Itoa((job.PollAfterMs + 999) / 1000)
	}
	header := w.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("Location", "/api/jobs/"+job.ID)
	header.Set("Retry-After", retry)
	return web.JSON(w, r, http.StatusAccepted, struct {
		Status string   `json:"status"`
		Data   Snapshot `json:"data"`
	}{"success", job})
}

func (s *Service) file(w http.ResponseWriter, r *http.Request) error {
	file, release, err := s.acquireFile(r.PathValue("id"))
	if err != nil {
		return err
	}
	defer release()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
	return SendFile(w, r, file.Path, file.MimeType, map[string]string{".mp3": "audio.mp3", ".mp4": "video.mp4"}[extension(file)])
}

func extension(file File) string {
	if file.MimeType == "audio/mpeg" {
		return ".mp3"
	}
	return ".mp4"
}

// SendFile streams a file as a download called name.
func SendFile(w http.ResponseWriter, r *http.Request, path, mimeType, name string) error {
	content, err := os.Open(path)
	if err != nil {
		return err
	}
	defer content.Close()
	info, err := content.Stat()
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeContent(w, r, "", info.ModTime(), content)
	return nil
}
