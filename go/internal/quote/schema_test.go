package quote

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

// testdata/problems.json holds payloads and what the Node version says about
// them; a valid one has no problem.
func TestProblemsLikeNode(t *testing.T) {
	data, err := os.ReadFile("testdata/problems.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Input   json.RawMessage
		Problem string
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 90 {
		t.Fatalf("only %d cases", len(cases))
	}
	for _, c := range cases {
		_, err := parse(c.Input)
		problem := ""
		if err != nil {
			problem = strings.TrimPrefix(err.Error(), "Invalid quote payload: ")
			if status := apperr.Status(err); status != 400 {
				t.Errorf("%.200s: status %d", c.Input, status)
			}
		}
		if problem != c.Problem {
			t.Errorf("%.200s:\n got %q\nwant %q", c.Input, problem, c.Problem)
		}
	}
}

func TestParseFillsInDefaults(t *testing.T) {
	p, err := parse([]byte(`{"messages":[{"from":{"id":-9,"name":"Nama"},"text":"Halo","replyMessage":{"name":"B"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	m := p.Messages[0]
	if p.Type != "quote" || p.Format != "png" || p.Background != "#FFFFFF" || p.Width != 512 || p.Height != 512 || p.Scale != 2 {
		t.Errorf("payload: %+v", p)
	}
	if !m.Avatar || m.ID != -9 || m.Name != "Nama" || m.Text != "Halo" || m.Photo != "" || m.Media != "" || m.Reply == nil || m.Reply.Name != "B" {
		t.Errorf("message: %+v", m)
	}
}
