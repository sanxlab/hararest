package xiaohongshu

import (
	"cmp"

	"github.com/sanxlab/hararest/go/internal/apperr"
)

type post struct {
	ID          string    `json:"id"`
	Uploaded    any       `json:"uploaded"`
	Type        string    `json:"type"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Author      author    `json:"author"`
	Tags        []tag     `json:"tags"`
	Liked       string    `json:"liked"`
	Saved       string    `json:"saved"`
	Share       string    `json:"share"`
	Comments    any       `json:"comments"`
	Recommended string    `json:"recommended"`
	Cover       *string   `json:"cover"`
	Images      []picture `json:"images"`
	Video       *video    `json:"video"`
}

type author struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Avatar string `json:"avatar"`
}

type tag struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type picture struct {
	URL       string `json:"url"`
	Width     any    `json:"width"`
	Height    any    `json:"height"`
	LivePhoto bool   `json:"livePhoto"`
}

type video struct {
	Width    any    `json:"width"`
	Height   any    `json:"height"`
	Bitrate  any    `json:"bitrate"`
	Duration any    `json:"duration"`
	Size     any    `json:"size"`
	URL      string `json:"url"`
}

// readPost finds the post in the state of a page. id comes from the link and is
// empty for a short one.
func readPost(state any, id string) (*post, error) {
	data := at(state, "noteData", "data")
	note := at(data, "noteData")
	if note == nil {
		note = desktopNote(state, id)
	}
	if note == nil {
		return nil, apperr.New(502, "Xiaohongshu did not provide the post data. Try a current share link; the post may be unavailable or require login.")
	}
	user, counts, pictures := at(note, "user"), at(note, "interactInfo"), list(at(note, "imageList"))
	result := &post{
		ID:          text(at(note, "noteId")),
		Uploaded:    number(at(note, "time")),
		Type:        cmp.Or(text(at(note, "type")), "normal"),
		Title:       text(at(note, "title")),
		Description: text(at(note, "desc")),
		Author:      author{text(at(user, "userId")), text(at(user, "nickName")), text(at(user, "avatar"))},
		Tags:        []tag{},
		Liked:       cmp.Or(text(at(counts, "likedCount")), "0"),
		Saved:       cmp.Or(text(at(counts, "collectedCount")), "0"),
		Share:       cmp.Or(text(at(counts, "shareCount")), "0"),
		Comments:    number(cmp.Or(at(data, "commentData", "commentCount"), at(counts, "commentCount"))),
		Recommended: cmp.Or(text(at(counts, "niceCount")), "0"),
		Images:      []picture{},
	}
	for _, item := range list(at(note, "tagList")) {
		result.Tags = append(result.Tags, tag{text(at(item, "id")), text(at(item, "name"))})
	}
	cover := imageURL(at(note, "cover"))
	if result.Type == "video" {
		result.Video = readVideo(at(note, "video", "media", "stream"))
	} else {
		result.Images = readPictures(pictures)
		cover = cmp.Or(samePicture(pictures, at(note, "cover", "fileId")), cover)
	}
	if result.Video == nil && len(result.Images) == 0 {
		return nil, apperr.New(502, "Xiaohongshu did not provide downloadable media for this post.")
	}
	if cover == "" && len(pictures) > 0 {
		cover = imageURL(pictures[0])
	}
	if cover != "" {
		result.Cover = &cover
	}
	return result, nil
}

// desktopNote finds the post in a page for desktops, which may hold several.
// Without an id, only a page with a single post is clear.
func desktopNote(state any, id string) any {
	notes, _ := at(state, "note", "noteDetailMap").(map[string]any)
	if id == "" && len(notes) == 1 {
		for _, only := range notes {
			return at(only, "note")
		}
	}
	return at(notes, id, "note")
}

func readPictures(items []any) []picture {
	pictures := []picture{}
	for _, item := range items {
		if url := imageURL(item); url != "" {
			live, _ := at(item, "livePhoto").(bool)
			pictures = append(pictures, picture{url, number(at(item, "width")), number(at(item, "height")), live})
		}
	}
	return pictures
}

// samePicture is the address of the first picture with the file id of the cover.
func samePicture(items []any, id any) string {
	if text(id) == "" {
		return ""
	}
	for _, item := range items {
		if url := imageURL(item); url != "" && text(at(item, "fileId")) == text(id) {
			return url
		}
	}
	return ""
}

func imageURL(image any) string {
	return text(at(image, "url"), at(image, "urlDefault"), at(image, "urlPre"))
}

func readVideo(streams any) *video {
	for _, codec := range []string{"h265", "h266", "h264", "av1"} {
		for _, stream := range list(at(streams, codec)) {
			if url := text(at(stream, "masterUrl")); url != "" {
				return &video{
					Width:    number(at(stream, "width")),
					Height:   number(at(stream, "height")),
					Bitrate:  number(at(stream, "videoBitrate")),
					Duration: number(at(stream, "duration")),
					Size:     number(at(stream, "size")),
					URL:      url,
				}
			}
		}
	}
	return nil
}
