package player

import (
	_ "embed"
	"strings"

	"github.com/sanxlab/hararest/go/internal/web"
)

// card is a track with a player for it that works in any page.
type card struct {
	track
	HTML string `json:"html"`
}

//go:embed card.html
var cardTemplate string

var escapeHTML = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")

func newCard(song track) card {
	// Metadata stays out of executable JavaScript. '<' is escaped even inside
	// JSON, so a title cannot end its element with a </script> tag.
	data, _ := web.Encode(song) // Plain values never fail.
	return card{song, strings.NewReplacer(
		"{{title}}", escapeHTML.Replace(song.Title),
		"{{artist}}", escapeHTML.Replace(song.Artist),
		"{{track}}", strings.ReplaceAll(string(data), "<", `\u003c`),
	).Replace(cardTemplate)}
}

func (c card) page() string {
	return `<!doctype html><html lang="id"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">` +
		`<title>Kotonehara Player</title></head><body>` + c.HTML + `</body></html>`
}
