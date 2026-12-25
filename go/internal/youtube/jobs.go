package youtube

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/jobs"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

var hosts = []string{"youtube.com", "youtu.be"}

type order struct{ url, format, quality string }

// CreateJob answers POST /api/youtube/jobs.
func (s *Service) CreateJob(queue *jobs.Service) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		wanted, err := readOrder(web.Body(r))
		if err != nil {
			return err
		}
		job, err := queue.Submit(fmt.Sprintf("%q", wanted), func(ctx context.Context) (jobs.Result, error) {
			return s.fulfil(ctx, wanted)
		}, jobs.WithKey(r.Header.Get("Idempotency-Key")))
		if err != nil {
			return err
		}
		return jobs.Accepted(w, r, jobs.Media, job)
	}
}

func readOrder(body []byte) (wanted order, err error) {
	invalid := apperr.New(400, "Body harus berisi url, format audio/video, dan quality opsional seperti 720p.")
	var fields map[string]any
	if json.Unmarshal(body, &fields) != nil {
		return order{}, invalid
	}
	for name, value := range fields {
		text, _ := value.(string)
		switch {
		case name == "url":
			wanted.url = trim(text)
		case name == "format" && (text == "audio" || text == "video"):
			wanted.format = text
		case name == "quality" && qualityFormat.MatchString(text):
			wanted.quality = text
		default:
			return order{}, invalid
		}
	}
	if wanted.url == "" || web.Length(wanted.url) > 2048 || wanted.format == "" {
		return order{}, invalid
	}
	if wanted.format == "audio" {
		wanted.quality = "" // It means nothing, so it does not make another order.
	}
	return wanted, checkLink(wanted.url)
}

// checkLink refuses what is not a link to YouTube. The address of the host
// takes a DNS lookup, so the job checks it.
func checkLink(link string) error {
	target, err := netguard.ParseURL(link)
	defaultPort := map[string]string{"http": "80", "https": "443"}
	switch {
	case err != nil, defaultPort[target.Scheme] != "" && target.Hostname() == "":
		return apperr.New(400, "URL YouTube tidak valid.")
	case defaultPort[target.Scheme] == "", target.User.String() != "", target.Port() != "" && target.Port() != defaultPort[target.Scheme],
		!netguard.AllowedHost(target.Hostname(), hosts):
		return apperr.New(400, "Gunakan URL HTTP(S) YouTube tanpa kredensial atau port khusus.")
	}
	return nil
}

func (s *Service) fulfil(ctx context.Context, wanted order) (jobs.Result, error) {
	if _, err := s.client.AssertPublic(ctx, wanted.url, hosts); err != nil {
		return nil, err
	}
	options := Download{Directory: filepath.Join(s.settings.TmpDir, "jobs"), MaxBytes: jobs.DefaultLimits.MaxFileBytes}
	mimeType := "video/mp4"
	var file string
	var err error
	if wanted.format == "audio" {
		mimeType = "audio/mpeg"
		file, err = s.DownloadAudio(ctx, wanted.url, options)
	} else {
		file, err = s.DownloadVideo(ctx, wanted.url, wanted.quality, options)
	}
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(file)
	if err != nil {
		return nil, err
	}
	return jobs.File{Path: file, Size: info.Size(), MimeType: mimeType}, nil
}
