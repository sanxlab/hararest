//go:build cgo

package quote

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/sanxlab/hararest/go/internal/canvas"
)

// Sizes in a bubble before scaling.
const (
	nameSize       = 18
	textSize       = 24
	replyNameSize  = 14
	replyTextSize  = 15
	avatarSize     = 50
	avatarGap      = 10
	minWidth       = 100
	maxNameWidth   = 300
	cornerRadius   = 25
	groupedRadius  = 7 // Corners that face another bubble of the same sender.
	pictureRadius  = 12
	tailSize       = 14
	glassWidth     = 1.25
	marginTop      = 4 // The margins leave room for the shadow.
	margin         = 12
	blockGap       = 5
	quoteBarWidth  = 3.5
	quoteRadius    = 7
	quoteIconSize  = 15
	quoteIconInset = 5
)

var (
	bubblePadding = padding{top: 12, right: 16, bottom: 12, left: 16}
	replyPadding  = padding{top: 6, right: 10, bottom: 6, left: 10}
	quotePadding  = padding{top: 6, right: 22, bottom: 6, left: 10}
)

var (
	black     = canvas.Color{A: 1}
	white     = canvas.Color{R: 1, G: 1, B: 1, A: 1}
	codeColor = canvas.Hex("#5887a7")
	linkColor = canvas.Hex("#6ab7ec")
)

func (t tone) color() canvas.Color {
	return canvas.Color{R: t[0] / 255, G: t[1] / 255, B: t[2] / 255, A: 1}
}

// corners are the radii from the top left, clockwise.
type corners [4]float64

func allCorners(radius float64) corners { return corners{radius, radius, radius, radius} }

type padding struct{ top, right, bottom, left float64 }

func (p padding) scaled(scale float64) padding {
	return padding{p.top * scale, p.right * scale, p.bottom * scale, p.left * scale}
}

// block is a part of a bubble. The parts stand below each other.
type block struct {
	width, height float64
	gap           float64 // Above it, unless it is the first.
	bleeds        bool    // Ignores the padding at the sides.
	paint         func(x, y float64)
}

// stack returns the size of blocks below each other. Sizes are whole pixels.
func stack(blocks []block, pad padding) (width, height float64) {
	height = pad.top + pad.bottom
	for i, block := range blocks {
		if i > 0 {
			height += block.gap
		}
		height += block.height
		if !block.bleeds {
			block.width += pad.left + pad.right
		}
		width = max(width, block.width)
	}
	return math.Ceil(width), math.Ceil(height)
}

func paint(blocks []block, x, y, width float64, pad padding) {
	y += pad.top
	for i, block := range blocks {
		if i > 0 {
			y += block.gap
		}
		left := x + pad.left
		if block.bleeds {
			left = x + max(0, (width-block.width)/2)
		}
		block.paint(round(left), round(y)) // Text between two pixels would blur.
		y += block.height
	}
}

// bubble is a message on its way to a picture.
type bubble struct {
	*sketch
	*message
	photo, media *canvas.Canvas
	scale        float64
	// Whether the message is from the same sender as the one before or after it.
	follows, precedes bool

	out    *canvas.Canvas
	tones  [7]tone
	accent tone // The colour of the sender.
	ink    canvas.Color
}

func (b *bubble) draw(p *payload) *canvas.Canvas {
	background := parseTone(p.Background)
	b.tones, b.ink = nameTones(background), white
	if background.light() {
		b.ink = black
	}
	b.accent = b.tones[1]
	if b.ID != 0 {
		b.accent = b.tones[toneOf(b.ID)]
	}
	b.accent = b.accent.readableOn(background.shade(0.55))
	width, height := float64(p.Width)*b.scale, float64(p.Height)*b.scale
	pad, least := bubblePadding.scaled(b.scale), minWidth*b.scale
	radii := allCorners(cornerRadius * b.scale)
	if b.follows {
		radii[0] = groupedRadius * b.scale
	}
	if b.precedes {
		radii[3] = groupedRadius * b.scale
	}

	var blocks []block
	if b.Name != "" {
		blocks = append(blocks, b.name(width)...)
	}
	replies := b.Reply != nil && b.Reply.Name != "" && b.Reply.Text != ""
	if replies {
		blocks = append(blocks, b.reply(width*0.9))
	}
	texts, textWidth := b.texts(width, height-textSize*b.scale)
	if b.media != nil {
		// A picture reaches to the edges it borders and takes over their corners.
		inner := allCorners(pictureRadius * b.scale)
		top, bottom := b.Name == "" && !replies, b.Text == ""
		if top {
			pad.top, inner[0], inner[1] = 0, radii[0], radii[1]
		}
		if bottom {
			pad.bottom, inner[2], inner[3] = 0, radii[2], radii[3]
		}
		if top && bottom {
			pad, least, inner = padding{}, 0, allCorners(cornerRadius*0.6*b.scale)
		}
		blocks = append(blocks, b.picture(max(width*2/3, textWidth), inner))
	}
	blocks = append(blocks, texts...)

	innerWidth, innerHeight := stack(blocks, pad)
	innerWidth = max(innerWidth, least)
	x, y := (avatarSize+avatarGap)*b.scale, marginTop*b.scale
	bottom := y + innerHeight
	if b.Avatar {
		bottom = max(bottom, y+(avatarSize+2)*b.scale)
	}
	b.out = b.New(x+innerWidth+margin*b.scale, bottom+margin*b.scale)
	b.backdrop(background, round(x), round(y), innerWidth, innerHeight, radii)
	paint(blocks, round(x), round(y), innerWidth, pad)
	if b.Avatar {
		b.avatar(0, max(0, bottom-(avatarSize+2)*b.scale), avatarSize*b.scale)
	}
	return b.out
}

func toneOf(id int64) int { return int(max(id, -id) % 7) }

// show returns a block for a picture, or none when a text had no letters.
func (b *bubble) show(picture *canvas.Canvas, gap float64) []block {
	if picture == nil {
		return nil
	}
	return []block{{width: float64(picture.Width), height: float64(picture.Height), gap: gap * b.scale, paint: func(x, y float64) {
		b.out.Draw(picture, x, y, canvas.Drawing{})
	}}}
}

// everywhere returns a style for all of a text.
func everywhere(kind, content string) []entity {
	return []entity{{Type: kind, Length: 2 * len(content)}}
}

func (b *bubble) name(width float64) []block {
	size := nameSize * b.scale
	t := b.cut(b.Name, everywhere("bold", b.Name), size)
	picture := b.write(t, t.fit(width, size), b.accent.color())
	if picture == nil {
		return nil
	}
	// The gradient would hide the colours of emojis.
	if !slices.ContainsFunc(t.pieces, func(p piece) bool { return p.kind == emojiPiece }) {
		picture.Tint(canvas.Gradient{X1: float64(picture.Width), From: b.accent.color(), To: b.accent.shade(0.25).color()})
	}
	// A very long name fades out instead of widening the bubble.
	if limit := round(maxNameWidth * b.scale); float64(picture.Width) > limit {
		height := float64(picture.Height)
		cropped := b.New(limit, height)
		cropped.Draw(picture, 0, 0, canvas.Drawing{From: canvas.Rect{W: limit, H: height}})
		fade := min(limit, round(height*0.9))
		cropped.Erase(canvas.Gradient{X0: limit - fade, X1: limit, To: black}, limit-fade, 0, fade, height)
		picture = cropped
	}
	return b.show(picture, 0)
}

func (b *bubble) reply(width float64) block {
	id := b.Reply.ID
	if id == 0 {
		id = b.ID
	}
	color := b.tones[toneOf(id)]
	line := func(content string, entities []entity, size float64, ink canvas.Color, gap float64) []block {
		t := b.cut(content, entities, size*b.scale)
		return b.show(b.write(t, t.fit(width, size*b.scale), ink), gap)
	}
	name := line(b.Reply.Name, everywhere("bold", b.Reply.Name), replyNameSize, color.color(), 0)
	return b.quote(append(name, line(b.Reply.Text, b.Reply.Entities, replyTextSize, b.ink, 3)...), color, replyPadding, false)
}

// texts returns the message with its quotations set apart, and the width of
// its first part.
func (b *bubble) texts(width, height float64) (blocks []block, first float64) {
	if b.Text == "" {
		return nil, 0
	}
	for i, part := range split(b.Text, b.Entities) {
		t := b.cut(part.text, part.entities, textSize*b.scale)
		shown := b.show(b.write(t, t.fit(width, height), b.ink), 2)
		if i == 0 && len(shown) > 0 {
			first = shown[0].width
		}
		if part.quote {
			shown = []block{b.quote(shown, b.accent, quotePadding, true)}
		}
		if len(blocks) == 0 && len(shown) > 0 {
			shown[0].gap = 0 // Letters bring their own distance to what is above.
		}
		blocks = append(blocks, shown...)
	}
	return blocks, first
}

type part struct {
	text     string
	entities []entity
	quote    bool
}

// split separates the quotations of a text from the rest.
func split(content string, entities []entity) []part {
	var quotes, styles []entity
	for _, entity := range entities {
		if entity.Type == "blockquote" {
			quotes = append(quotes, entity)
		} else {
			styles = append(styles, entity)
		}
	}
	if len(quotes) == 0 {
		return []part{{content, entities, false}}
	}
	slices.SortStableFunc(quotes, func(a, b entity) int { return cmp.Compare(a.Offset, b.Offset) })

	units := utf16.Encode([]rune(content))
	var parts []part
	add := func(start, end int, quote bool) {
		for !quote && start < end && units[start] == '\n' {
			start++
		}
		for !quote && start < end && units[end-1] == '\n' {
			end--
		}
		if start >= end {
			return
		}
		p := part{text: string(utf16.Decode(units[start:end])), quote: quote}
		for _, entity := range styles {
			from, to := max(entity.Offset, start), min(entity.Offset+entity.Length, end)
			if from < to {
				entity.Offset, entity.Length = from-start, to-from
				p.entities = append(p.entities, entity)
			}
		}
		parts = append(parts, p)
	}
	position := 0
	for _, quote := range quotes {
		if quote.Offset >= position { // Of two that overlap, the first counts.
			add(position, quote.Offset, false)
			position = quote.Offset + quote.Length
			add(quote.Offset, position, true)
		}
	}
	add(position, len(units), false)
	return parts
}

// quote puts blocks on a tinted background with a bar at the left.
func (b *bubble) quote(blocks []block, color tone, pad padding, icon bool) block {
	pad = pad.scaled(b.scale)
	width, height := stack(blocks, pad)
	return block{width: width, height: height, gap: blockGap * b.scale, paint: func(x, y float64) {
		solid := b.New(width, height)
		outline(solid, width, height, allCorners(quoteRadius*b.scale), 0)
		solid.Fill(color.color())
		b.out.Draw(solid, x, y, canvas.Drawing{Alpha: 0.14})
		b.out.Draw(solid, x, y, canvas.Drawing{From: canvas.Rect{W: quoteBarWidth * b.scale, H: height}})
		if icon {
			size := quoteIconSize * b.scale
			b.out.Draw(b.quotationMark(size, color), x+width-size-quoteIconInset*b.scale, y+quoteIconInset*b.scale, canvas.Drawing{})
		}
		paint(blocks, x, y, width, pad)
	}}
}

func (b *bubble) quotationMark(size float64, color tone) *canvas.Canvas {
	c := b.New(size, size)
	r := size * 0.09
	for _, x := range []float64{size * 0.08, size * 0.44} {
		y := size * 0.15
		c.MoveTo(x+2*r, y+r)
		c.Circle(x+r, y+r, r)
		c.MoveTo(x+2*r, y+r)
		c.QuadTo(x+r*2.2, y+size*0.35, x+r*0.3, y+size*0.4)
		c.LineTo(x+r*0.3, y+size*0.32)
		c.QuadTo(x+r*1.5, y+size*0.27, x+r*0.8, y+r)
		c.ClosePath()
	}
	c.Fill(color.color())
	return c
}

// picture shows the attached picture as large as size allows.
func (b *bubble) picture(size float64, radii corners) block {
	source := b.media
	width, height := float64(source.Width), float64(source.Height)
	scale := size / max(width, height)
	width, height = width*scale, height*scale
	return block{width: width, height: height, gap: blockGap * b.scale, bleeds: true, paint: func(x, y float64) {
		b.out.Save()
		b.out.Translate(x, y)
		outline(b.out, width, height, radii, 0)
		b.out.Clip()
		b.out.Draw(source, 0, 0, canvas.Drawing{W: width, H: height})
		b.out.Restore()
	}}
}

// avatar shows the photo of the sender, or their initials, in a circle.
func (b *bubble) avatar(x, y, size float64) {
	b.out.Save()
	defer b.out.Restore()
	b.out.Translate(x, y)
	b.out.BeginPath()
	b.out.Circle(size/2, size/2, size/2)
	b.out.Clip()
	if b.photo != nil {
		b.out.Draw(b.photo, 0, 0, canvas.Drawing{W: size, H: size})
		return
	}
	colors := avatarTones[toneOf(b.ID)]
	b.out.FillRect(canvas.Gradient{X1: size, Y1: size, From: colors[0].color(), To: colors[1].color()}, 0, 0, size, size)
	letters, large := initials(b.Name), 0.48
	if len(letters) > 1 {
		large = 0.38
	}
	text := strings.Join(letters, "")
	if len(b.emojis.Find([]rune(text))) == 0 {
		b.out.Text(white, text, canvas.Font{Bold: true, Size: size * large}, size/2, size/2, canvas.Center, true)
		return
	}
	t := b.cut(text, everywhere("bold", text), size*large) // Knows the colours of emojis.
	picture := b.write(t, t.fit(size*2, size), white)
	b.out.Draw(picture, round((size-float64(picture.Width))/2), round((size-float64(picture.Height))/2), canvas.Drawing{})
}

// initials returns the first letters of the first and the last word.
func initials(name string) []string {
	words := strings.Fields(strings.ToUpper(name))
	if len(words) == 0 {
		return []string{"?"}
	}
	if len(words) > 2 {
		words = []string{words[0], words[len(words)-1]}
	}
	for i, word := range words {
		characters := []rune(word)
		for end, limit := range canvas.Breaks(word) {
			if end > 0 && limit.Character {
				words[i] = string(characters[:end])
				break
			}
		}
	}
	return words
}

// outline draws the path of a box with round corners, and with a tail at the
// bottom left when its size is above zero.
func outline(c *canvas.Canvas, width, height float64, radii corners, tail float64) {
	for i := range radii {
		radii[i] = min(radii[i], width/2, height/2)
	}
	c.BeginPath()
	c.MoveTo(radii[0], 0)
	c.ArcTo(width, 0, width, height, radii[1])
	c.ArcTo(width, height, 0, height, radii[2])
	if tail > 0 {
		c.LineTo(-tail, height)
		c.CurveTo(-tail*0.4, height, 0, height-radii[3]*0.3, 0, height-radii[3])
	} else {
		c.ArcTo(0, height, 0, 0, radii[3])
	}
	c.ArcTo(0, 0, width, 0, radii[0])
	c.ClosePath()
}

// backdrop draws the bubble itself: a coloured box with a hairline of light
// around it, a brighter upper edge and a soft shadow.
func (b *bubble) backdrop(color tone, x, y, width, height float64, radii corners) {
	tail := 0.0
	if b.Avatar {
		tail = tailSize * b.scale
	}
	left := math.Ceil(tail * 0.8)
	box := b.New(width+left, height)
	box.Translate(left, 0)
	outline(box, width, height, radii, tail)
	box.Fill(color.color())
	box.Clip()
	line := glassWidth * b.scale
	box.Stroke(white.Alpha(0.07), line*2) // Only the inner half is visible.
	box.Stroke(canvas.Gradient{Y1: height * 0.4, From: white.Alpha(0.16), To: white.Alpha(0)}, line*2.6)
	b.out.Draw(box, x-left, y, canvas.Drawing{Shadow: &canvas.Shadow{Color: black.Alpha(0.24), Blur: 6 * b.scale, Y: 2 * b.scale}})
}
