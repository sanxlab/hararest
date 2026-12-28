package youtube

import (
	"context"
	"errors"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sanxlab/hararest/go/internal/jobs"
)

func TestDownloadJobs(t *testing.T) {
	for _, tt := range []struct{ body, kind, content, sort string }{
		{`{"url":" ` + video + ` ","format":"video","quality":"720p"}`, "video/mp4", "media mp4", "res:720,vcodec:h264,ext:mp4:m4a"},
		{`{"url":"` + video + `","format":"audio","quality":"720p"}`, "audio/mpeg", "media mp3", ""},
	} {
		s := setup(t, saveBoth)
		handler := server(t, s)
		accepted := post(t, handler, tt.body)
		if accepted.Header().Get("Cache-Control") != "no-store" || accepted.Header().Get("Retry-After") != "3" {
			t.Errorf("answer = %v", accepted.Header())
		}
		job := finish(t, handler, accepted)
		result, _ := job.Result.(map[string]any)
		if job.State != jobs.Ready || result["kind"] != "file" || result["mimeType"] != tt.kind || result["size"] != 9.0 {
			t.Fatalf("job = %+v", job)
		}
		file := httptest.NewRecorder()
		handler.ServeHTTP(file, httptest.NewRequest("GET", accepted.Header().Get("Location")+"/file", nil))
		if file.Code != 200 || file.Body.String() != tt.content {
			t.Errorf("file = %d %s", file.Code, file.Body)
		}
		got := calls(t, s.settings.Path)
		if len(got) != 1 || got[0][len(got[0])-1] != videoPage || (tt.sort != "") != slices.Contains(got[0], tt.sort) || slices.Contains(got[0], "-S") != (tt.sort != "") {
			t.Errorf("yt-dlp got %q", got)
		}
		if !strings.HasPrefix(got[0][slices.Index(got[0], "-o")+1], s.settings.TmpDir+"/jobs/") {
			t.Errorf("yt-dlp wrote outside the directory of the jobs: %q", got)
		}
	}
}

func TestRefusesInvalidJobs(t *testing.T) {
	s := setup(t, saveBoth)
	handler := server(t, s)
	shape := `{"status":"fail","message":"Body harus berisi url, format audio/video, dan quality opsional seperti 720p."}`
	broken := `{"status":"fail","message":"URL YouTube tidak valid."}`
	foreign := `{"status":"fail","message":"Gunakan URL HTTP(S) YouTube tanpa kredensial atau port khusus."}`
	for body, want := range map[string]string{
		`{}`:                                     shape,
		`[]`:                                     shape,
		`{"url":"` + video + `"}`:                shape,
		`{"url":"` + video + `","format":"exe"}`: shape,
		`{"url":"` + video + `","format":"AUDIO"}`:                                      shape,
		`{"url":"  ","format":"audio"}`:                                                 shape,
		`{"url":5,"format":"audio"}`:                                                    shape,
		`{"url":"https://youtu.be/` + strings.Repeat("a", 2032) + `","format":"audio"}`: shape,
		`{"url":"` + video + `","format":"video","quality":"--exec=evil"}`:              shape,
		`{"url":"` + video + `","format":"video","quality":""}`:                         shape,
		`{"url":"` + video + `","format":"video","quality":null}`:                       shape,
		`{"url":"` + video + `","format":"video","quality":720}`:                        shape,
		`{"url":"` + video + `","format":"audio","quality":"x"}`:                        shape,
		`{"url":"` + video + `","format":"audio","extra":true}`:                         shape,
		`{"URL":"` + video + `","format":"audio"}`:                                      shape,
		`{"url":"youtu.be/jNQXAC9IVRw","format":"audio"}`:                               broken,
		`{"url":"https://","format":"audio"}`:                                           broken,
		// yt-dlp reads this host as 127.0.0.1, browsers and Node as youtube.com.
		`{"url":"http://youtube.com\\@127.0.0.1/v","format":"audio"}`: broken,
		`{"url":"http://localhost/private","format":"audio"}`:         foreign,
		`{"url":"ftp://youtube.com/v","format":"audio"}`:              foreign,
		`{"url":"https://youtube.com.evil.test/v","format":"audio"}`:  foreign,
		`{"url":"https://notyoutube.com/v","format":"audio"}`:         foreign,
		`{"url":"https://user:pass@youtube.com/v","format":"audio"}`:  foreign,
		`{"url":"https://youtube.com:8443/v","format":"audio"}`:       foreign,
	} {
		expect(t, post(t, handler, body), 400, want)
	}
	if got := calls(t, s.settings.Path); len(got) > 0 {
		t.Errorf("yt-dlp ran: %q", got)
	}
}

func TestRepeatedJobs(t *testing.T) {
	s := setup(t, saveBoth)
	handler := server(t, s)
	const key = "test-download-key-123"
	location := func(body string) string {
		t.Helper()
		answer := post(t, handler, body, "Idempotency-Key", key)
		if answer.Code != 202 {
			t.Fatalf("got %d %s", answer.Code, answer.Body)
		}
		return answer.Header().Get("Location")
	}
	first := location(`{"url":"` + video + `","format":"audio"}`)
	// The quality of a song means nothing.
	if again := location(`{"format":"audio","quality":"720p","url":" ` + video + `"}`); again != first {
		t.Error("the same request with the same key started another job")
	}
	other := `{"status":"fail","message":"Idempotency-Key sudah dipakai untuk permintaan berbeda."}`
	expect(t, post(t, handler, `{"url":"`+video+`","format":"video"}`, "Idempotency-Key", key), 409, other)
	expect(t, post(t, handler, `{"url":"`+video+`x","format":"audio"}`, "Idempotency-Key", key), 409, other)

	const second = "test-download-key-456"
	expect(t, post(t, handler, `{"url":"`+video+`","format":"audio"}`, "Idempotency-Key", "short"), 400,
		`{"status":"fail","message":"Idempotency-Key harus terdiri dari 16–128 huruf, angka, _ atau -."}`)
	if post(t, handler, `{"url":"`+video+`","format":"video"}`, "Idempotency-Key", second).Code != 202 {
		t.Fatal("a second key was refused")
	}
	expect(t, post(t, handler, `{"url":"`+video+`","format":"video","quality":"720p"}`, "Idempotency-Key", second), 409, other)
}

// The syntax of a URL is checked at once, its address when the job runs.
func TestJobChecksTheAddress(t *testing.T) {
	for _, tt := range []struct {
		addresses []netip.Addr
		err       error
		want      string
	}{
		{nil, errors.New("no such host"), "DNS resolution failed for domain: youtu.be"},
		{[]netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil, "Target URL resolves to a private or restricted IP address."},
	} {
		s := setup(t, saveBoth)
		s.client.Lookup = func(context.Context, string) ([]netip.Addr, error) { return tt.addresses, tt.err }
		handler := server(t, s)
		if job := finish(t, handler, post(t, handler, `{"url":"`+video+`","format":"audio"}`)); job.State != jobs.Failed || job.Error != tt.want {
			t.Errorf("job = %+v, want %q", job, tt.want)
		}
		if got := calls(t, s.settings.Path); len(got) > 0 {
			t.Errorf("yt-dlp ran: %q", got)
		}
	}
}

func TestFailedJobHidesTheReason(t *testing.T) {
	s := setup(t, "echo private >&2; exit 1")
	handler := server(t, s)
	job := finish(t, handler, post(t, handler, `{"url":"`+video+`","format":"video"}`))
	if job.State != jobs.Failed || job.Error != "Gagal menyiapkan media. Coba lagi nanti." {
		t.Errorf("job = %+v", job)
	}
	entries, err := os.ReadDir(s.settings.TmpDir + "/jobs")
	if err != nil || len(entries) > 0 {
		t.Errorf("left %v, %v", entries, err)
	}
}
