package bilibili

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

var (
	videoID = regexp.MustCompile(`^BV[0-9A-Za-z]{10}$`)

	errMedia = apperr.New(502, "Invalid media data from Bilibili.")
)

// video is one part of a video with its files.
type video struct {
	ID               string      `json:"id"`
	AID              json.Number `json:"aid"`
	URL              string      `json:"url"`
	Title            string      `json:"title"`
	Description      string      `json:"description"`
	Thumbnail        string      `json:"thumbnail"`
	Author           author      `json:"author"`
	Uploaded         json.Number `json:"uploaded"`
	Duration         json.Number `json:"duration"`
	Page             json.Number `json:"page"`
	CID              json.Number `json:"cid"`
	Pages            []part      `json:"pages"`
	RequestedQuality json.Number `json:"requestedQuality"`
	files
	Headers map[string]string `json:"headers"`
}

type author struct {
	ID     json.Number `json:"id"`
	Name   string      `json:"name"`
	Avatar string      `json:"avatar"`
}

type part struct {
	CID      json.Number `json:"cid"`
	Page     json.Number `json:"page"`
	Title    string      `json:"title"`
	Duration json.Number `json:"duration"`
}

type files struct {
	AvailableQualities []json.Number `json:"availableQualities"`
	Format             string        `json:"format"` // dash or progressive
	RequiresMerge      bool          `json:"requiresMerge"`
	Media              []file        `json:"media"`
}

type file struct {
	Type       string      `json:"type"` // video, audio or muxed
	Quality    json.Number `json:"quality"`
	Label      string      `json:"label"`
	URL        string      `json:"url"`
	BackupURLs []string    `json:"backupUrls"`
	MIMEType   string      `json:"mimeType"`
	Codecs     string      `json:"codecs"`
	Bandwidth  json.Number `json:"bandwidth"`
	Width      json.Number `json:"width,omitempty"`
	Height     json.Number `json:"height,omitempty"`
	Size       json.Number `json:"size,omitempty"`
	Order      json.Number `json:"order,omitempty"`
	Duration   json.Number `json:"duration,omitempty"`
}

// video reads the details of a video, then the files of one of its parts.
func (s *Service) video(ctx context.Context, id string, page int, quality json.Number) (*video, error) {
	name := "bvid"
	if number, old := strings.CutPrefix(id, "av"); old {
		name, id = "aid", number
	}
	data, err := s.ask(ctx, "/x/web-interface/wbi/view", "/x/web-interface/view", netguard.Query(name, id))
	if err != nil {
		return nil, err
	}
	result, err := readDetails(data)
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(result.Pages, func(part part) bool { return float(part.Page) == float64(page) })
	if index < 0 {
		return nil, apperr.New(400, "Requested Bilibili video page does not exist.")
	}
	part := result.Pages[index]
	result.URL = fmt.Sprintf("https://www.bilibili.com/video/%s/?p=%s", result.ID, part.Page)
	result.CID, result.Page, result.Duration, result.RequestedQuality = part.CID, part.Page, part.Duration, quality

	data, err = s.ask(ctx, "/x/player/playurl", "/x/player/wbi/playurl",
		netguard.Query("bvid", result.ID, "cid", part.CID.String(), "qn", quality.String(), "fnval", "4048", "fourk", "1"))
	if err != nil {
		return nil, err
	}
	result.files, err = readFiles(data)
	return result, err
}

func readDetails(data any) (*video, error) {
	var check checker
	from, _ := data.(object)
	owner := need[object](&check, from, "owner")
	result := &video{
		ID:          need[string](&check, from, "bvid"),
		AID:         need[json.Number](&check, from, "aid"),
		Title:       need[string](&check, from, "title"),
		Description: optional[string](&check, from, "desc"),
		Thumbnail:   optional[string](&check, from, "pic"),
		Uploaded:    optional[json.Number](&check, from, "pubdate"),
		Author: author{
			ID:     need[json.Number](&check, owner, "mid"),
			Name:   need[string](&check, owner, "name"),
			Avatar: optional[string](&check, owner, "face"),
		},
		Headers: headers,
	}
	check.expect(videoID.MatchString(result.ID) && whole(float(result.AID), 1))
	for _, from := range list[object](&check, need[[]any](&check, from, "pages")) {
		part := part{
			CID:      need[json.Number](&check, from, "cid"),
			Page:     need[json.Number](&check, from, "page"),
			Title:    need[string](&check, from, "part"),
			Duration: need[json.Number](&check, from, "duration"),
		}
		check.expect(whole(float(part.CID), 1) && whole(float(part.Page), 1))
		result.Pages = append(result.Pages, part)
	}
	if check.failed || len(result.Pages) == 0 {
		return nil, errMedia
	}
	return result, nil
}

// readFiles reads what there is to download: pictures and sound in separate
// files, or else segments with both that follow each other.
func readFiles(data any) (files, error) {
	var check checker
	from, _ := data.(object)
	labels := labels{
		list[json.Number](&check, optional[[]any](&check, from, "accept_quality")),
		list[string](&check, optional[[]any](&check, from, "accept_description")),
	}
	dash := nullable[object](&check, from, "dash")
	videos := readStreams(&check, "video", optional[[]any](&check, dash, "video"))
	sounds := readStreams(&check, "audio", nullable[[]any](&check, dash, "audio"))
	segments := readSegments(&check, from)
	switch {
	case check.failed:
		return files{}, errMedia
	case len(videos) > 0:
		found := files{Format: "dash", RequiresMerge: len(sounds) > 0, Media: append(videos, sounds...)}
		for i := range videos {
			found.Media[i].Label = labels.of(videos[i].Quality)
			found.AvailableQualities = append(found.AvailableQualities, videos[i].Quality)
		}
		found.AvailableQualities = slices.Compact(found.AvailableQualities)
		return found, nil
	case len(segments) == 0:
		return files{}, apperr.New(502, "Bilibili returned no playable media. Login or regional access may be required.")
	}
	for i := range segments {
		if segments[i].URL == "" {
			return files{}, apperr.New(502, "Invalid Bilibili media URL.")
		}
		segments[i].Label = labels.of(segments[i].Quality)
	}
	return files{[]json.Number{segments[0].Quality}, "progressive", len(segments) > 1, segments}, nil
}

// labels are the names Bilibili gives the qualities of one video.
type labels struct {
	qualities []json.Number
	names     []string
}

func (l labels) of(quality json.Number) string {
	if i := slices.Index(l.qualities, quality); i >= 0 && i < len(l.names) && l.names[i] != "" {
		return l.names[i]
	}
	for _, known := range qualities {
		if known.number == quality {
			return known.name
		}
	}
	return quality.String()
}

// readStreams reads the files with only video or only audio, the best first.
func readStreams(check *checker, kind string, items []any) []file {
	var streams []file
	for _, from := range list[object](check, items) {
		stream := file{
			Type:      kind,
			Quality:   need[json.Number](check, from, "id"),
			URL:       mediaURL(cmp.Or(optional[string](check, from, "baseUrl"), optional[string](check, from, "base_url"))),
			MIMEType:  cmp.Or(optional[string](check, from, "mimeType"), optional[string](check, from, "mime_type"), kind+"/mp4"),
			Codecs:    optional[string](check, from, "codecs"),
			Bandwidth: optional[json.Number](check, from, "bandwidth"),
			Width:     optional[json.Number](check, from, "width"),
			Height:    optional[json.Number](check, from, "height"),
		}
		stream.BackupURLs = mediaURLs(check, optional[[]any](check, from, "backup_url"))
		if preferred := optional[[]any](check, from, "backupUrl"); preferred != nil {
			stream.BackupURLs = mediaURLs(check, preferred)
		}
		if kind == "audio" {
			stream.Label = fmt.Sprintf("%.0f kbps", math.Floor(float(stream.Bandwidth)/1000+0.5))
			stream.Width, stream.Height = "", ""
		}
		if stream.URL != "" {
			streams = append(streams, stream)
		}
	}
	slices.SortStableFunc(streams, func(a, b file) int {
		return cmp.Or(cmp.Compare(float(b.Quality), float(a.Quality)), cmp.Compare(float(b.Bandwidth), float(a.Bandwidth)))
	})
	return streams
}

func readSegments(check *checker, from object) []file {
	quality, kind := need[json.Number](check, from, "quality"), "video/x-flv"
	if strings.Contains(optional[string](check, from, "format"), "mp4") {
		kind = "video/mp4"
	}
	var segments []file
	for _, from := range list[object](check, optional[[]any](check, from, "durl")) {
		segment := file{
			Type:       "muxed",
			Quality:    quality,
			URL:        mediaURL(need[string](check, from, "url")),
			BackupURLs: mediaURLs(check, nullable[[]any](check, from, "backup_url")),
			MIMEType:   kind,
			Size:       optional[json.Number](check, from, "size"),
			Order:      need[json.Number](check, from, "order"),
		}
		if length := optional[json.Number](check, from, "length"); length != "" {
			segment.Duration = json.Number(strconv.FormatFloat(float(length)/1000, 'f', -1, 64))
		}
		segments = append(segments, segment)
	}
	slices.SortStableFunc(segments, func(a, b file) int { return cmp.Compare(float(a.Order), float(b.Order)) })
	return segments
}

// mediaURL is the address of a file as clients get it, or "" when it is not an
// ordinary web address.
func mediaURL(raw string) string {
	address, err := parseURL(raw)
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Host == "" || address.User != nil {
		return ""
	}
	return address.String()
}

func mediaURLs(check *checker, items []any) []string {
	urls := []string{}
	for _, raw := range list[string](check, items) {
		if address := mediaURL(raw); address != "" {
			urls = append(urls, address)
		}
	}
	return urls
}
