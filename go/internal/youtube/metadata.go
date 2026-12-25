package youtube

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// SearchResult is a video that a search found.
type SearchResult struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	Thumbnail string  `json:"thumbnail"`
	Duration  float64 `json:"duration"` // Seconds; 0 when unknown.
	Views     float64 `json:"views"`
	Channel   Channel `json:"channel"`
	URL       string  `json:"url"`
}

// Channel is who published a video that a search found.
type Channel struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

// VideoInfo describes one video.
type VideoInfo struct {
	ID          string            `json:"id"`
	Title       string            `json:"title"`
	Thumbnail   string            `json:"thumbnail"`
	Description Optional[string]  `json:"description,omitzero"`
	Duration    Optional[float64] `json:"duration,omitzero"` // Seconds; null for a live stream.
	Views       Optional[float64] `json:"views,omitzero"`
	Likes       Optional[float64] `json:"likes,omitzero"`
	Comments    Optional[float64] `json:"comments,omitzero"`
	Uploaded    Optional[string]  `json:"uploaded,omitzero"` // Like 20241231.
	Channel     ChannelInfo       `json:"channel"`
	Videos      []string          `json:"videos"` // Qualities, like 360p.
}

// ChannelInfo describes who published a video.
type ChannelInfo struct {
	ID          Optional[string]  `json:"id,omitzero"`
	Handle      Optional[string]  `json:"handle,omitzero"`
	Name        Optional[string]  `json:"name,omitzero"`
	Subscribers Optional[float64] `json:"subscribers,omitzero"`
	Verified    Optional[bool]    `json:"verified,omitzero"`
}

// Optional is a value as yt-dlp gave it. What yt-dlp left out is left out of
// our answer too, and its null stays null. Value is the zero value for both.
type Optional[T any] struct {
	Value       T
	given, null bool
}

func (o *Optional[T]) UnmarshalJSON(text []byte) error {
	o.given, o.null = true, string(text) == "null"
	return json.Unmarshal(text, &o.Value)
}

func (o Optional[T]) MarshalJSON() ([]byte, error) {
	if o.null {
		return []byte("null"), nil
	}
	return web.Encode(o.Value)
}

// Info describes a video.
func (s *Service) Info(ctx context.Context, url string) (*VideoInfo, error) {
	// yt-dlp finds another host than ParseURL in some texts, so it only gets the
	// form that was checked.
	address, err := netguard.ParseURL(url)
	if err != nil {
		return nil, err
	}
	output, err := s.run(ctx, "--no-playlist", "--playlist-end", "1", "-j", "--", address.String())
	var found struct {
		ID, Title            string
		Description          Optional[string]
		Duration             Optional[float64]
		ViewCount            Optional[float64] `json:"view_count"`
		LikeCount            Optional[float64] `json:"like_count"`
		CommentCount         Optional[float64] `json:"comment_count"`
		UploadDate           Optional[string]  `json:"upload_date"`
		ChannelID            Optional[string]  `json:"channel_id"`
		UploaderID           Optional[string]  `json:"uploader_id"`
		Uploader             Optional[string]
		ChannelFollowerCount Optional[float64] `json:"channel_follower_count"`
		ChannelIsVerified    Optional[bool]    `json:"channel_is_verified"`
		Formats              []format
	}
	if err == nil {
		err = json.Unmarshal(output.Stdout, &found)
	}
	if err != nil {
		return nil, conceal(ctx, "YTDL info failed", err, "Failed to fetch video info.")
	}
	return &VideoInfo{
		ID: found.ID, Title: found.Title, Thumbnail: "https://i.ytimg.com/vi/" + found.ID + "/maxresdefault.jpg",
		Description: found.Description, Duration: found.Duration,
		Views: found.ViewCount, Likes: found.LikeCount, Comments: found.CommentCount, Uploaded: found.UploadDate,
		Channel: ChannelInfo{
			ID: found.ChannelID, Handle: found.UploaderID, Name: found.Uploader,
			Subscribers: found.ChannelFollowerCount, Verified: found.ChannelIsVerified,
		},
		Videos: qualities(found.Formats),
	}, nil
}

type format struct {
	Ext           string
	Width, Height float64
}

// qualities lists the MP4 formats by the short side of the frame, lowest first:
// a vertical 360x640 video is 360p too. The width is not always known.
func qualities(formats []format) []string {
	var sides []float64
	for _, format := range formats {
		if format.Ext != "mp4" || format.Height <= 0 {
			continue
		}
		side := format.Height
		if format.Width > 0 {
			side = min(side, format.Width)
		}
		sides = append(sides, side)
	}
	slices.Sort(sides)
	labels := []string{}
	for _, side := range slices.Compact(sides) {
		labels = append(labels, fmt.Sprintf("%vp", side))
	}
	return labels
}

// Search finds up to limit videos.
func (s *Service) Search(ctx context.Context, query string, limit int) ([]SearchResult, error) {
	output, err := s.run(ctx, fmt.Sprintf("ytsearch%d:%s", limit, query), "--flat-playlist", "-j", "--no-warnings")
	results := []SearchResult{}
	if err == nil {
		results, err = readResults(string(output.Stdout))
	}
	if err != nil {
		return nil, conceal(ctx, "YTDL search failed", err, "Failed to search YouTube.")
	}
	return results, nil
}

// readResults reads one JSON object per line.
func readResults(output string) ([]SearchResult, error) {
	results := []SearchResult{}
	for line := range strings.Lines(output) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var found struct {
			ID, Title, URL, Channel, Uploader string
			ChannelID                         string `json:"channel_id"`
			Duration                          float64
			ViewCount                         float64 `json:"view_count"`
			Thumbnails                        []struct{ URL string }
		}
		if err := json.Unmarshal([]byte(line), &found); err != nil {
			return nil, err
		}
		thumbnail := ""
		if count := len(found.Thumbnails); count > 0 {
			thumbnail = found.Thumbnails[count-1].URL // The largest.
		}
		results = append(results, SearchResult{
			ID: found.ID, Title: found.Title,
			Thumbnail: cmp.Or(thumbnail, "https://i.ytimg.com/vi/"+found.ID+"/hqdefault.jpg"),
			Duration:  found.Duration, Views: found.ViewCount,
			Channel: Channel{Name: cmp.Or(found.Channel, found.Uploader), ID: found.ChannelID},
			URL:     cmp.Or(found.URL, "https://www.youtube.com/watch?v="+found.ID),
		})
	}
	return results, nil
}
