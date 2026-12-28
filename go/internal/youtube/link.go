package youtube

import (
	"regexp"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

var hosts = []string{"youtube.com", "youtu.be"}

// names are the links that name something to play, without their host, and the
// page of what they name. YouTube ignores what follows the ID of a video, such
// as the end of a sentence.
var names = []struct {
	link *regexp.Regexp
	page string
}{
	{regexp.MustCompile(`^/(?:(?:shorts|live|embed|v|e)/|(?:watch)?/?\?(?:.*?&)??v=)([\w-]{11})`), "/watch?v="},
	{regexp.MustCompile(`^/(?:playlist|watch)/?\?(?:.*?&)??list=([\w-]+)`), "/playlist?list="},
	{regexp.MustCompile(`^/clip/([\w-]+)`), "/clip/"},
}

// playable returns the page of the video, clip or playlist that a link names.
// yt-dlp gets nothing else of the link: it opens any page with the cookies of
// our account, and /logout ends their login. It also finds another host than
// ParseURL in some texts.
func playable(link string) (string, error) {
	target, err := netguard.ParseURL(link)
	if err != nil {
		return "", err
	}
	host, rest := "www.youtube.com", target.EscapedPath()+"?"+target.RawQuery
	switch target.Hostname() {
	case "youtu.be":
		rest = "/v" + rest
	case "music.youtube.com": // yt-dlp asks for the streams of a song in its own way.
		host = target.Hostname()
	}
	for _, kind := range names {
		if name := kind.link.FindStringSubmatch(rest); name != nil {
			return "https://" + host + kind.page + name[1], nil
		}
	}
	return "", apperr.New(400, "Link ini tidak menunjuk ke video atau playlist YouTube.")
}
