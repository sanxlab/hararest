//go:build cgo

package quote

import (
	"math"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sanxlab/hararest/go/internal/canvas"
	"github.com/sanxlab/hararest/go/internal/emoji"
)

// style is how a piece of text looks.
type style struct{ bold, italic, mono, link, spoiler, underline, strike bool }

func (s *style) add(kind string) {
	switch kind {
	case "bold":
		s.bold = true
	case "italic":
		s.italic = true
	case "underline":
		s.underline = true
	case "strikethrough":
		s.strike = true
	case "spoiler":
		s.spoiler = true
	case "code", "pre":
		s.mono = true
	case "url", "text_link":
		s.link = true
	}
}

type kind int

const (
	word kind = iota
	space
	newline
	emojiPiece
)

// piece is a part of a text that stays on one line when it can.
type piece struct {
	kind  kind
	text  string
	style style
	emoji *emoji.Emoji
	width float64
}

// text is a text cut into pieces and measured in one size.
type text struct {
	pieces          []piece
	size            float64
	ascent, descent float64
	ruler           *canvas.Canvas
	split           map[int][]letter // What letters returned before.
}

const (
	// Emojis are a little larger than the letters around them.
	emojiScale = 1.15
	// No line starts with one of these, so they stick to the piece before.
	closing = `.,!?:;)]}%"'’”…、。，．！）］々〉》」』】〟ーヽヾゝゞ｝？`
	// No line ends with one of these, so they stick to the piece after.
	opening = `〈《「『【〝（［｛‘“`
)

// cut prepares a text for layout.
func (s *sketch) cut(content string, entities []entity, size float64) *text {
	t := &text{size: size, ruler: s.ruler, split: map[int][]letter{}}
	t.ascent, t.descent = s.lineBox(size)
	content = strings.ReplaceAll(content, "і", "i") // The Ukrainian letter looks the same.
	characters := []rune(content)

	styles := make([]style, len(characters))
	unit := 0 // Entities count UTF-16 units.
	for i, character := range characters {
		for _, entity := range entities {
			if entity.Offset <= unit && unit < entity.Offset+entity.Length {
				styles[i].add(entity.Type)
			}
		}
		unit += max(1, utf16.RuneLen(character))
	}

	// A piece ends with a word, where the style changes, and around every
	// ideograph, because Chinese and Japanese lines may break anywhere.
	ends := make([]bool, len(characters)+1)
	ideograph := false
	for i, limit := range canvas.Breaks(content)[:len(characters)] {
		if limit.Character {
			before := ideograph
			ideograph = isIdeograph(characters[i])
			ends[i] = limit.Word || before || ideograph || i > 0 && styles[i] != styles[i-1]
		}
	}
	emojis := s.emojis.Find(characters)
	for _, match := range emojis {
		ends[match.Start], ends[match.End] = true, true
	}
	for start := 0; start < len(characters); {
		p := piece{style: styles[start]}
		end := start + 1
		if len(emojis) > 0 && emojis[0].Start == start {
			p.kind, p.emoji, p.width, end = emojiPiece, emojis[0].Emoji, size*emojiScale, emojis[0].End
			emojis = emojis[1:]
		} else {
			for end < len(characters) && !ends[end] {
				end++
			}
			if strings.ContainsRune("\r\n", characters[start]) {
				p.kind = newline
			} else if isSpace(characters[start]) {
				p.kind = space
			}
		}
		p.text = string(characters[start:end])
		t.add(p)
		start = end
	}
	for i := range t.pieces {
		if p := &t.pieces[i]; p.kind == word || p.kind == space {
			p.width = t.ruler.Measure(p.text, t.font(i)).Width
		}
	}
	return t
}

// add appends a piece, or joins it with the last one where no line may break.
func (t *text) add(p piece) {
	if len(t.pieces) > 0 {
		last := &t.pieces[len(t.pieces)-1]
		if p.kind == word && last.kind == word && p.style == last.style && (isOneOf(closing, p.text) || isOneOf(opening, last.text)) {
			last.text += p.text
			return
		}
	}
	t.pieces = append(t.pieces, p)
}

func isOneOf(set, text string) bool {
	character, size := utf8.DecodeRuneInString(text)
	return size == len(text) && strings.ContainsRune(set, character)
}

func isSpace(r rune) bool {
	return strings.ContainsRune("\t\v\f \u1680\u2028\u2029\u205f\u3000", r) || 0x2000 <= r && r <= 0x200a
}

func isIdeograph(r rune) bool {
	return 0x1100 <= r && r <= 0x11ff || 0x2e80 <= r && r <= 0x2eff || 0x3000 <= r && r <= 0x4dbf ||
		0x4e00 <= r && r <= 0x9fff || 0xac00 <= r && r <= 0xd7af || 0xf900 <= r && r <= 0xfaff
}

func isRightToLeft(r rune) bool {
	return 0x0591 <= r && r <= 0x07ff || r == 0x200f || r == 0x202b || r == 0x202e || 0xfb1d <= r && r <= 0xfdfd || 0xfe70 <= r && r <= 0xfefc
}

func (t *text) font(i int) canvas.Font {
	look := t.pieces[i].style
	return canvas.Font{Mono: look.mono, Bold: look.bold, Italic: look.italic, Size: t.size}
}

// lineBox returns how far a line of text reaches above and below its baseline.
// It depends on the font alone, so letters never move the lines. Some fonts
// draw stacked accents outside the box they claim, and emojis need room too.
func (s *sketch) lineBox(size float64) (ascent, descent float64) {
	font := canvas.Font{Size: size}
	above, below := s.ruler.Measure("ẤÅЇĎ", font), s.ruler.Measure("jqyḑộ", font)
	return math.Ceil(max(above.Ascent, above.InkAscent, size*0.85)), math.Ceil(max(below.Descent, below.InkDescent, size*0.3))
}

type letter struct {
	text  string
	width float64
}

// letters measures every letter of a piece by itself.
func (t *text) letters(i int) []letter {
	if letters, ok := t.split[i]; ok {
		return letters
	}
	characters := []rune(t.pieces[i].text)
	var letters []letter
	start := 0
	for end, limit := range canvas.Breaks(t.pieces[i].text) {
		if end > start && limit.Character {
			part := string(characters[start:end])
			letters = append(letters, letter{part, t.ruler.Measure(part, t.font(i)).Width})
			start = end
		}
	}
	t.split[i] = letters
	return letters
}

// span is a piece, or some letters of one, at its place on a line. To is 0 when
// the rest of the piece follows.
type span struct {
	piece, from, to int
	x, width        float64
}

type line struct {
	spans    []span
	y, width float64
	rtl, cut bool
}

type layout struct {
	lines         []line
	width, height float64
	truncated     bool
}

func (t *text) lineHeight() float64 { return t.size * 1.2 }

// wrap breaks a text into lines of at most the given width. What does not fit
// into the height is left out.
func (t *text) wrap(width, height float64) *layout {
	result := &layout{}
	current := line{y: t.ascent, rtl: t.rtl(0)}
	lastSpace, untilSpace := -1, line{} // Where the current line may still end.

	finish := func(next int) {
		result.lines = append(result.lines, current)
		current = line{y: current.y + t.lineHeight(), rtl: t.rtl(next)}
		lastSpace = -1
	}
	put := func(s span) {
		current.spans = append(current.spans, s)
		current.width += s.width
	}
	// spread puts the letters of a piece on as many lines as they need. It
	// reports whether all of them found a place.
	spread := func(i int, letters []letter, room float64) bool {
		started := len(current.spans) > 0
		for from := 0; ; started = false {
			to := fitting(letters, from, room)
			s := span{piece: i, from: from, to: to}
			for _, letter := range letters[from:to] {
				s.width += letter.width
			}
			if to == len(letters) {
				s.to = 0
				put(s)
				return true
			}
			put(s)
			if !started && current.y+t.lineHeight()+t.descent > height {
				return false
			}
			finish(i)
			from, room = to, width
		}
	}

pieces:
	for i := 0; i < len(t.pieces); i++ {
		p := t.pieces[i]
		full := current.y+t.lineHeight() > height
		switch {
		case p.kind == newline:
			if full && i+1 < len(t.pieces) {
				result.truncated = true
				break pieces
			}
			finish(i + 1)
			continue
		case current.width+p.width <= width:
			if p.kind == space {
				lastSpace, untilSpace = i, current
			}
		case p.kind == space:
			// Spaces may hang over the edge.
			current.spans = append(current.spans, span{piece: i, width: p.width})
			continue
		case len(current.spans) == 0:
			if letters := t.letters(i); len(letters) > 1 {
				if !spread(i, letters, width) {
					result.truncated = true
					break pieces
				}
				continue
			}
		case full:
			result.truncated = true
			break pieces
		case lastSpace >= 0:
			current, i = untilSpace, lastSpace
			finish(i + 1)
			continue
		default:
			letters := t.letters(i)
			if room := width - current.width; fitting(letters, 0, room) < len(letters) {
				if !spread(i, letters, room) {
					result.truncated = true
					break pieces
				}
				continue
			}
			finish(i)
		}
		put(span{piece: i, width: p.width})
	}
	if result.truncated {
		t.shorten(&current, width)
	}
	if len(current.spans) > 0 {
		result.lines = append(result.lines, current)
	}

	for _, line := range result.lines {
		result.width = max(result.width, line.width)
		result.height = line.y + t.descent
		x := 0.0
		for i := range line.spans {
			line.spans[i].x = x
			x += line.spans[i].width
		}
	}
	return result
}

// fitting returns the end of the letters that fit into a room, at least one.
func fitting(letters []letter, from int, room float64) int {
	to, width := from+1, letters[from].width
	for ; to < len(letters) && width+letters[to].width <= room; to++ {
		width += letters[to].width
	}
	return to
}

// rtl reports whether the line that starts with piece i runs from right to left.
func (t *text) rtl(i int) bool {
	for ; i < len(t.pieces); i++ {
		if p := t.pieces[i]; p.kind == word || p.kind == emojiPiece {
			if strings.ContainsFunc(p.text, isRightToLeft) {
				return true
			}
			if !strings.ContainsFunc(p.text, func(r rune) bool { return r < 0x2c00 }) {
				return false
			}
		}
	}
	return false
}

// shorten makes room for an ellipsis at the end of a line.
func (t *text) shorten(l *line, width float64) {
	l.cut = true
	if len(l.spans) == 0 {
		return
	}
	room := width - t.ruler.Measure("…", t.font(l.spans[len(l.spans)-1].piece)).Width
	count, used := 1, l.spans[0].width
	for ; count < len(l.spans) && used+l.spans[count].width <= room; count++ {
		used += l.spans[count].width
	}
	l.spans, l.width = l.spans[:count], used
}

// fit wraps a text into the narrowest box that needs no more lines than the
// given width, so the last line is not much shorter than the others.
func (t *text) fit(width, height float64) *layout {
	best := t.wrap(width, height)
	if len(best.lines) <= 1 || best.truncated {
		return best
	}
	low, high := best.width/float64(len(best.lines))*0.7, best.width
	for _, piece := range t.pieces {
		low = max(low, piece.width)
	}
	for high-low > 2 {
		middle := (low + high) / 2
		if trial := t.wrap(middle, height); len(trial.lines) <= len(best.lines) && !trial.truncated {
			high = middle
		} else {
			low = middle
		}
	}
	return t.wrap(math.Ceil(high), height)
}

// write draws a text in its smallest box. It returns nil when nothing is
// visible.
func (s *sketch) write(t *text, l *layout, color canvas.Color) *canvas.Canvas {
	if l.width == 0 {
		return nil
	}
	c := s.New(math.Ceil(l.width), math.Ceil(l.height))
	for _, line := range l.lines {
		// A line from right to left is the mirror image of one from left to right.
		place := func(x, width float64) float64 {
			if line.rtl {
				return l.width - x - width
			}
			return x
		}
		for _, span := range line.spans {
			p := t.pieces[span.piece]
			x := place(span.x, span.width)
			switch p.kind {
			case emojiPiece:
				if picture := s.emojiPicture(p.emoji); picture != nil {
					c.Draw(picture, x, line.y-t.size*0.85, canvas.Drawing{W: p.width, H: p.width})
				} else {
					c.Show(p.text, x, line.y-t.size*0.85, p.width)
				}
			case word:
				content, width := p.text, p.width
				if span.from > 0 || span.to > 0 {
					letters := t.letters(span.piece)[span.from:]
					if span.to > 0 {
						letters = letters[:span.to-span.from]
					}
					content = ""
					for _, letter := range letters {
						content += letter.text
					}
					width = c.Measure(content, t.font(span.piece)).Width
				}
				paint := color
				switch {
				case p.style.mono:
					paint = codeColor
				case p.style.link:
					paint = linkColor
				case p.style.spoiler:
					paint = color.Alpha(0.15)
				}
				c.Text(paint, content, t.font(span.piece), x, line.y, canvas.Left, false)
				if p.style.strike {
					c.FillRect(paint, x, line.y-t.size/2.8, width, t.size*0.1)
				}
				if p.style.underline {
					c.FillRect(paint, x, line.y+2, width, t.size*0.1)
				}
			}
		}
		if line.cut {
			last := line.spans[len(line.spans)-1]
			font := t.font(last.piece)
			c.Text(color, "…", font, place(last.x+last.width, c.Measure("…", font).Width), line.y, canvas.Left, false)
		}
	}
	return c
}
