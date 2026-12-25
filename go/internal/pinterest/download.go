package pinterest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

var (
	relayCall = regexp.MustCompile(`window\.__PWS_RELAY_REGISTER_COMPLETED_REQUEST(?:__)?\(`)
	mp4       = regexp.MustCompile(`(?i)\.mp4(?:[?#]|$)`)
	smallSize = regexp.MustCompile(`236x|474x|736x`)
	// The id of a pin in its address, where a title can come before it.
	pinPath = regexp.MustCompile(`^/pin/(?:[^/]*--)?([^/]+)`)
)

type media struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Author      string `json:"author"`
	URL         string `json:"url"`
	Type        string `json:"type"`
}

// pin is what the page of a pin says about it.
type pin struct {
	Title, GridTitle                                                            string
	CloseupDescription, CloseupUnifiedDescription, GridDescription, Description string

	Videos       videos
	SpecOriginal *picture `json:"imageSpec_orig"`
	Original     *picture `json:"images_orig"`
	Width736     *picture `json:"images_736x"`
	Width474     *picture `json:"images_474x"`
	Width236     *picture `json:"images_236x"`

	CloseupUnifiedAttribution, OriginPinner, Pinner *person
}

type videos struct{ VideoURLs json.RawMessage }

type person struct{ FullName, Username string }

type picture struct{ URL string }

// statePin is a pin in the state of a page.
type statePin struct {
	Title                     string
	GridTitle                 string `json:"grid_title"`
	CloseupDescription        string `json:"closeup_description"`
	CloseupUnifiedDescription string `json:"closeup_unified_description"`
	GridDescription           string `json:"grid_description"`
	Description               string
	Videos                    struct {
		List json.RawMessage `json:"video_list"`
	}
	Images struct {
		Original *picture `json:"orig"`
		Width736 *picture `json:"736x"`
		Width474 *picture `json:"474x"`
		Width236 *picture `json:"236x"`
	}
	Attribution  *owner `json:"closeup_unified_attribution"`
	OriginPinner *owner `json:"origin_pinner"`
	Pinner       *owner
}

func (s *Service) download(ctx context.Context, link string) (*media, error) {
	page, err := s.client.Page(ctx, netguard.Request{URL: link, Header: map[string]string{"User-Agent": userAgent}}, hosts)
	if err != nil {
		return nil, err
	}
	document, err := goquery.NewDocumentFromReader(bytes.NewReader(page.Body))
	if err != nil {
		return nil, err
	}
	for _, script := range document.Find("script").EachIter() {
		if found := readPin(script.Text()); found != nil {
			return found.media()
		}
	}
	if found := readState(document.Find("#__PWS_INITIAL_PROPS__").Text(), page.URL.Path); found != nil {
		return found.media()
	}
	return nil, apperr.New(502, "Could not find Pinterest pin data")
}

// readState finds the pin at path in the state that a page starts with. About
// every third page has it there instead of in the answer of a query.
func readState(state, path string) *pin {
	id := pinPath.FindStringSubmatch(path)
	var props struct {
		State struct{ Pins map[string]*statePin } `json:"initialReduxState"`
	}
	_ = json.Unmarshal([]byte(state), &props) // As in readPin.
	if id == nil || props.State.Pins[id[1]] == nil {
		return nil
	}
	found := props.State.Pins[id[1]]
	return &pin{
		Title: found.Title, GridTitle: found.GridTitle,
		CloseupDescription: found.CloseupDescription, CloseupUnifiedDescription: found.CloseupUnifiedDescription,
		GridDescription: found.GridDescription, Description: found.Description,
		Videos:   videos{found.Videos.List},
		Original: found.Images.Original, Width736: found.Images.Width736, Width474: found.Images.Width474, Width236: found.Images.Width236,
		CloseupUnifiedAttribution: found.Attribution.person(), OriginPinner: found.OriginPinner.person(), Pinner: found.Pinner.person(),
	}
}

func (o *owner) person() *person {
	if o == nil {
		return nil
	}
	return &person{FullName: o.FullName, Username: o.Username}
}

// readPin finds a pin in a script that hands the answer of a query to the page.
// The arguments of that call are JSON: today the name of the query and its
// answer, on older pages only the answer.
func readPin(script string) *pin {
	call := relayCall.FindStringIndex(script)
	if call == nil {
		return nil
	}
	arguments, closed := strings.CutSuffix(strings.TrimSuffix(strings.TrimSpace(script[call[1]:]), ";"), ")")
	if !closed {
		return nil
	}
	type query struct{ Data *pin }
	var answers []struct {
		Data struct{ V3GetPinQuery, V3GetPinQueryV2 *query }
	}
	// An error is no reason to stop: a value of another type stays empty.
	_ = json.Unmarshal([]byte("["+arguments+"]"), &answers)
	for _, answer := range answers {
		if found := cmp.Or(answer.Data.V3GetPinQuery, answer.Data.V3GetPinQueryV2); found != nil && found.Data != nil {
			return found.Data
		}
	}
	return nil
}

func (p *pin) media() (*media, error) {
	result := &media{
		Title:       cmp.Or(p.Title, p.GridTitle),
		Description: cmp.Or(p.CloseupDescription, p.CloseupUnifiedDescription, p.GridDescription, p.Description),
		URL:         firstMP4(p.Videos.VideoURLs),
		Type:        "video",
	}
	if author := cmp.Or(p.CloseupUnifiedAttribution, p.OriginPinner, p.Pinner); author != nil {
		result.Author = cmp.Or(author.FullName, author.Username)
	}
	if result.URL != "" {
		return result, nil
	}
	image := cmp.Or(p.SpecOriginal, p.Original, p.Width736, p.Width474, p.Width236)
	if image == nil || image.URL == "" {
		return nil, errors.New("the Pinterest pin has no media")
	}
	result.Type, result.URL = "image", image.URL
	if size := smallSize.FindStringIndex(image.URL); size != nil {
		result.URL = image.URL[:size[0]] + "originals" + image.URL[size[1]:]
	}
	return result, nil
}

// firstMP4 is the address of the first MP4 file in videos, an object in which
// the order counts.
func firstMP4(videos json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(videos))
	if start, _ := decoder.Token(); start != json.Delim('{') {
		return ""
	}
	for decoder.More() {
		var video struct{ URL string }
		_, _ = decoder.Token() // The name of the video.
		_ = decoder.Decode(&video)
		if mp4.MatchString(video.URL) {
			return video.URL
		}
	}
	return ""
}
