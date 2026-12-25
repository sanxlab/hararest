package tiktok

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/proc"
	"github.com/sanxlab/hararest/go/internal/web"
)

const (
	pageSize = 15
	// yt-dlp walks every earlier page again to reach a later one.
	maxOffset = 150
	// Together they stay below Heroku's 30 s limit for one request. The embed page
	// may be read twice; it normally answers within a second.
	embedTimeout = 3 * time.Second
	queueWait    = 5 * time.Second
	listTimeout  = 16 * time.Second
	// What yt-dlp prints about each post, as JSON.
	template = "%(.{id,title,description,duration,timestamp,view_count,repost_count,comment_count," +
		"track,artists,uploader,uploader_id,channel,thumbnails})j"
)

var (
	validName  = regexp.MustCompile(`^[A-Za-z0-9_.]{1,24}$`)
	postID     = regexp.MustCompile(`^\d+$`)
	embedState = regexp.MustCompile(`(?s)<script[^>]+id="__FRONTITY_CONNECT_STATE__"[^>]*>(.*?)</script>`)
)

// user lists the latest posts of a public account, 15 per page. The cursor is
// the number of posts to skip.
func (s *Service) user(w http.ResponseWriter, r *http.Request) error {
	params := web.Query(r)
	username := params.Get("username")
	if username == "" {
		return apperr.New(400, "Username is required")
	}
	name := strings.TrimPrefix(strings.TrimSpace(username), "@")
	if !validName.MatchString(name) {
		return apperr.New(400, "Username TikTok tidak valid.")
	}
	cursor := cmp.Or(params.Get("cursor"), "0")
	offset, err := strconv.ParseUint(cursor, 10, 64)
	if err != nil || len(cursor) > 3 || offset > maxOffset {
		return apperr.New(400, "Cursor TikTok tidak valid.")
	}
	// Usernames ignore case, but TikTok only finds the lower-case form.
	page, err := s.profile(r.Context(), strings.ToLower(name), int(offset))
	if err != nil {
		return err
	}
	return web.Success(w, r, page)
}

func (s *Service) profile(ctx context.Context, name string, offset int) (*feed, error) {
	page, err := s.readEmbed(ctx, name)
	if err != nil {
		return nil, err
	}
	if page != nil && len(page.VideoList) == 0 {
		return &feed{Lists: []post{}, NextID: "", Next: false}, nil
	}
	videos, failure := s.list(ctx, name, offset)
	if len(videos) == 0 {
		// TikTok refuses the embed page now and then, and nothing else tells a missing
		// account from a failed listing. So ask once more before giving up.
		if failure != nil && page == nil {
			if page, err = s.readEmbed(ctx, name); err != nil {
				return nil, err
			}
		}
		if page != nil && offset == 0 {
			return &feed{Lists: page.posts(name), NextID: "", Next: false}, nil
		}
		if failure != nil {
			return nil, failure
		}
	}

	avatar := ""
	if page != nil {
		avatar = page.UserInfo.AvatarThumbURL
	}
	result := &feed{Lists: []post{}, NextID: "", Next: false}
	for _, video := range videos[:min(len(videos), pageSize)] {
		result.Lists = append(result.Lists, video.post(name, avatar))
	}
	// A run that stopped halfway may have left posts behind.
	more := len(videos) > pageSize || (failure != nil && len(videos) > 0)
	if next := offset + len(result.Lists); more && next <= maxOffset {
		result.NextID, result.Next = strconv.Itoa(next), true
	}
	return result, nil
}

// embedPage is TikTok's public embed page. It settles whether an account exists
// and carries about ten recent posts, without their duration.
type embedPage struct {
	UserInfo  struct{ ID, UniqueID, Nickname, AvatarThumbURL string }
	VideoList []struct {
		ID, Desc, CoverURL string
		PlayCount          float64
		PrivateItem        bool
	}
}

// readEmbed fails only when there is no such account. A nil page could not be
// read, which says nothing about the account.
func (s *Service) readEmbed(ctx context.Context, name string) (*embedPage, error) {
	var page *embedPage
	response, err := s.client.Page(ctx, netguard.Request{URL: "https://www.tiktok.com/embed/@" + name, Timeout: embedTimeout}, []string{"tiktok.com"})
	if status := netguard.StatusOf(err); status == 400 || status == 404 {
		return nil, apperr.New(404, "Akun TikTok tidak ditemukan atau bersifat privat.")
	} else if err == nil {
		page, err = parseEmbed(response.Body)
	}
	if err != nil {
		slog.Warn("TikTok embed page could not be read", "error", err)
	}
	return page, nil
}

func parseEmbed(html []byte) (*embedPage, error) {
	match := embedState.FindSubmatch(html)
	if match == nil {
		return nil, errors.New("the page has no account data")
	}
	var state struct {
		Source struct{ Data map[string]embedPage }
	}
	if err := decode(match[1], &state); err != nil {
		return nil, err
	}
	pages := state.Source.Data
	for _, address := range slices.Sorted(maps.Keys(pages)) {
		if page := pages[address]; page.VideoList != nil {
			return &page, nil
		}
	}
	return nil, errors.New("the page has no video list")
}

func (p *embedPage) posts(name string) []post {
	owner := author{ID: p.UserInfo.ID, Username: cmp.Or(p.UserInfo.UniqueID, name), Nickname: p.UserInfo.Nickname, Avatar: p.UserInfo.AvatarThumbURL}
	posts := []post{}
	for _, video := range p.VideoList {
		if postID.MatchString(video.ID) && !video.PrivateItem {
			entry := newEntry(video.ID, owner)
			entry.Title, entry.Cover, entry.Played = video.Desc, video.CoverURL, round(video.PlayCount)
			posts = append(posts, entry)
		}
	}
	return posts
}

// listed is a post as yt-dlp describes it.
type listed struct {
	ID, Title, Description string
	Duration, Timestamp    float64
	Views                  float64 `json:"view_count"`
	Reposts                float64 `json:"repost_count"`
	Comments               float64 `json:"comment_count"`
	Track                  string
	Artists                []any
	Uploader, Channel      string
	UploaderID             string `json:"uploader_id"`
	Thumbnails             []struct{ ID, URL string }
}

// list asks yt-dlp for one page, plus one post to learn whether another page
// follows. Posts are printed as they are found, so a run that fails halfway
// returns some as well as its error.
func (s *Service) list(ctx context.Context, name string, offset int) ([]listed, error) {
	var output proc.Output
	err := s.processes.DoWithin(ctx, queueWait, func() (err error) {
		output, err = proc.Run(ctx, proc.Command{
			Path: s.ytdlp,
			Args: []string{
				"--ignore-config", "--flat-playlist", "--lazy-playlist",
				"--playlist-items", fmt.Sprintf("%d:%d", offset+1, offset+pageSize+1),
				"--socket-timeout", "8", "--print", template,
				"--", "https://www.tiktok.com/@" + name,
			},
			Timeout: listTimeout, MaxOutput: 4 << 20,
		})
		return err
	})
	var videos []listed
	for line := range bytes.Lines(output.Stdout) {
		var video listed
		// A line can be blank, or cut short when the process was stopped.
		if decode(line, &video) == nil && postID.MatchString(video.ID) {
			videos = append(videos, video)
		}
	}
	failure, ok := errors.AsType[*proc.Error](err)
	if !ok {
		return videos, err
	}
	reason := cmp.Or(strings.TrimSpace(string(failure.Stderr)), failure.Error())
	slog.Warn("yt-dlp could not list a TikTok account", "listed", len(videos), "timedOut", failure.TimedOut,
		"detail", fmt.Sprintf("%.300s", reason[strings.LastIndexByte(reason, '\n')+1:]))
	return videos, apperr.New(502, "Daftar video TikTok sedang tidak bisa diambil. Coba lagi nanti.")
}

func (v listed) post(name, avatar string) post {
	entry := newEntry(v.ID, author{ID: v.UploaderID, Username: cmp.Or(v.Uploader, name), Nickname: v.Channel, Avatar: avatar})
	entry.Title = cmp.Or(v.Description, v.Title)
	if len(v.Thumbnails) > 0 {
		cover := slices.IndexFunc(v.Thumbnails, func(image struct{ ID, URL string }) bool { return image.ID == "cover" })
		entry.Cover = v.Thumbnails[max(cover, 0)].URL
	}
	var artists []string
	for _, artist := range v.Artists {
		if artist, ok := artist.(string); ok {
			artists = append(artists, artist)
		}
	}
	entry.MusicInfo.Name, entry.MusicInfo.Author = v.Track, strings.Join(artists, ", ")
	entry.Duration, entry.Uploaded = round(v.Duration), round(v.Timestamp)
	entry.Played, entry.Comments, entry.Share = round(v.Views), round(v.Comments), round(v.Reposts)
	return entry
}

// newEntry is a post in a list. It has no media links: /api/tiktok/download
// finds those per post.
func newEntry(id string, owner author) post {
	return post{
		ID: id, Region: "", Title: "", Cover: "", Duration: 0, Size: 0, Video: null, Images: nil, Music: "",
		MusicInfo: music{ID: "", Name: "", Cover: "", Author: "", Duration: 0},
		Played:    0, Comments: 0, Share: 0, Download: 0, Uploaded: 0, Author: owner,
	}
}

// round rounds halves up.
func round(value float64) float64 { return math.Floor(value + 0.5) }
