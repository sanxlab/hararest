package bilibili

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sanxlab/hararest/go/internal/fakeweb"
	"github.com/sanxlab/hararest/go/internal/homehelper"
)

// house is a home helper with its own way to Bilibili.
type house struct {
	provider
	status int // The helper's own failure, if any.
	asked  []string
}

func (h *house) helper() *homehelper.Helper {
	helper := homehelper.New(func(name string) string {
		return map[string]string{"HOME_HELPER_URL": "http://100.64.0.1:20129", "HOME_HELPER_TOKEN": strings.Repeat("t", 43)}[name]
	})
	helper.HTTP = fakeweb.Web{"100.64.0.1:20129": h.serve}.HTTP()
	return helper
}

func (h *house) serve(w http.ResponseWriter, r *http.Request) {
	var question struct {
		URL     string
		Headers map[string]string
	}
	if err := json.NewDecoder(r.Body).Decode(&question); err != nil || r.Method != "POST" || r.URL.Path != "/bilibili" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	h.asked = append(h.asked, question.URL+" "+question.Headers["Cookie"])
	if h.status != 0 {
		w.WriteHeader(h.status)
		return
	}
	request, _ := http.NewRequest("GET", question.URL, nil)
	for name, value := range question.Headers {
		request.Header.Set(name, value)
	}
	answer, err := fakeweb.Web{request.URL.Host: h.answer}.RoundTrip(request)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer answer.Body.Close()
	w.Header().Set("Upstream-Status", strconv.Itoa(answer.StatusCode))
	w.Header().Set("Upstream-Location", answer.Header.Get("Location"))
	_, _ = io.Copy(w, answer.Body)
}

// Bilibili refuses its API and pages to data centers, but not short links.
func TestAsksBilibiliFromHome(t *testing.T) {
	home := &house{provider: provider{answers: map[string]string{viewPath: view, playPath: play}}}
	server := &provider{session: "test,secret", home: home.helper(), answers: map[string]string{"/abc123": link + "&p=2"}}
	got := data[struct {
		Page  int
		Media []struct{ URL string }
	}](t, "a short link", server.get("", "url", "https://b23.tv/abc123"))
	if got.Page != 2 || len(got.Media) == 0 {
		t.Errorf("answer = %+v, want part 2 with its files", got)
	}
	server.expectAsked(t, "https://b23.tv/abc123")
	if len(home.asked) != 2 {
		t.Fatalf("home was asked for %q, want the details and the files", home.asked)
	}
	for i, path := range []string{viewPath, playPath} {
		if !strings.HasPrefix(home.asked[i], "https://api.bilibili.com"+path+"?") || !strings.HasSuffix(home.asked[i], " SESSDATA=test%2Csecret") {
			t.Errorf("request %d from home = %s, want %s with the login", i, home.asked[i], path)
		}
	}
	for name, value := range headers {
		if sent := home.requests[0].Header.Get(name); sent != value {
			t.Errorf("%s from home = %q, want %q", name, sent, value)
		}
	}
}

func TestReadsPostsFromHome(t *testing.T) {
	home := &house{provider: provider{answers: map[string]string{pagePath: opusLink + "/moved", pagePath + "/moved": page(threePictures)}}}
	server := &provider{session: "test,secret", home: home.helper()}
	if got := server.get("", "url", opusLink); got.status != 200 {
		t.Errorf("answer = %d %s, want a post", got.status, got.body)
	}
	server.expectAsked(t)
	if want := []string{opusLink + " ", opusLink + "/moved "}; !slices.Equal(home.asked, want) {
		t.Errorf("home was asked for %q, want %q without the login", home.asked, want)
	}
}

func TestKeepsWhatBilibiliSaysAtHome(t *testing.T) {
	home := &house{provider: provider{answers: map[string]string{viewPath: "412", viewFallback: `{"code":-404}`}}}
	server := &provider{home: home.helper(), answers: map[string]string{viewPath: view, playPath: play}}
	server.get("", "url", link).expectFailure(t, "a video that is gone", 404, "Bilibili video was not found or is unavailable.")
	server.expectAsked(t)
	if len(home.asked) != 2 {
		t.Errorf("home was asked for %q, want both endpoints", home.asked)
	}
}

func TestAsksDirectlyWithoutHelpFromHome(t *testing.T) {
	for name, status := range map[string]int{"older helper": 404, "busy": 429, "no internet at home": 502} {
		home := &house{status: status}
		server := &provider{home: home.helper(), answers: map[string]string{viewPath: view, playPath: play}}
		if got := server.get("", "url", link); got.status != 200 || len(server.requests) != 2 || len(home.asked) != 2 {
			t.Errorf("%s: answer = %d %s after %d requests, %d from home", name, got.status, got.body, len(server.requests), len(home.asked))
		}
	}
}
