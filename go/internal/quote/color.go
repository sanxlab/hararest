package quote

import (
	"fmt"
	"math"
	"strconv"
)

// tone is a colour with a red, green and blue part from 0 to 255.
type tone [3]float64

// parseTone reads #rrggbb.
func parseTone(text string) tone {
	value, _ := strconv.ParseUint(text[1:], 16, 32)
	return tone{float64(value >> 16 & 255), float64(value >> 8 & 255), float64(value & 255)}
}

func (t tone) String() string { return fmt.Sprintf("#%02x%02x%02x", int(t[0]), int(t[1]), int(t[2])) }

func (t tone) each(change func(float64) float64) tone {
	for i, part := range t {
		t[i] = min(max(0, change(part)), 255)
	}
	return t
}

// shade makes a colour lighter (above 0) or darker (below 0).
func (t tone) shade(amount float64) tone {
	return t.each(func(part float64) float64 { return round(part + part*amount) })
}

// round rounds halves up, like JavaScript.
func round(value float64) float64 { return math.Floor(value + 0.5) }

// light reports whether dark text is easier to read on a colour.
func (t tone) light() bool {
	return math.Sqrt(0.299*t[0]*t[0]+0.587*t[1]*t[1]+0.114*t[2]*t[2]) > 127.5
}

func (t tone) brightness() float64 { return (t[0]*299 + t[1]*587 + t[2]*114) / 1000 }

// readableOn moves a colour towards a medium brightness when it is too similar
// to its background.
func (t tone) readableOn(background tone) tone {
	own, other := t.brightness(), background.brightness()
	if (max(own, other)+0.05)/(min(own, other)+0.05) >= 4.5 {
		return t
	}
	const medium = 175
	change := math.Ceil((medium - own) / 2)
	if other < own {
		change = -math.Ceil((own - medium) / 2)
	}
	return t.each(func(part float64) float64 { return part + change })
}

// hsl returns the hue, saturation and lightness of a colour, each from 0 to 1.
func (t tone) hsl() (h, s, l float64) {
	r, g, b := t[0]/255, t[1]/255, t[2]/255
	high, low := max(r, g, b), min(r, g, b)
	l = (high + low) / 2
	if high == low {
		return 0, 0, l
	}
	s = (high - low) / min(high+low, 2-high-low)
	switch high {
	case r:
		h = (g - b) / (high - low)
	case g:
		h = (b-r)/(high-low) + 2
	default:
		h = (r-g)/(high-low) + 4
	}
	return math.Mod(h/6+1, 1), s, l
}

func fromHSL(h, s, l float64) tone {
	part := func(offset float64) float64 {
		k := math.Mod(offset+h*12, 12)
		return round((l - s*min(l, 1-l)*max(-1, min(k-3, 9-k, 1))) * 255)
	}
	return tone{part(0), part(8), part(4)}
}

var (
	onLight = [7]tone{
		{0xfc, 0x5c, 0x51}, {0xfa, 0x79, 0x0f}, {0x89, 0x5d, 0xd5}, {0x0f, 0xb2, 0x97}, {0x0f, 0xc9, 0xd6}, {0x3c, 0xa5, 0xec}, {0xd5, 0x4f, 0xaf},
	}
	onDark = [7]tone{
		{0xff, 0x8e, 0x86}, {0xff, 0xa3, 0x57}, {0xb1, 0x8f, 0xff}, {0x4d, 0xd6, 0xbf}, {0x45, 0xe8, 0xd1}, {0x7a, 0xc9, 0xff}, {0xff, 0x7f, 0xd5},
	}
	avatarTones = [7][2]tone{
		{{0xff, 0x88, 0x5e}, {0xff, 0x51, 0x6a}}, {{0xff, 0xcd, 0x6a}, {0xff, 0xa8, 0x5c}}, {{0xe0, 0xa2, 0xf3}, {0xd6, 0x69, 0xed}},
		{{0xa0, 0xde, 0x7e}, {0x54, 0xcb, 0x68}}, {{0x53, 0xed, 0xd6}, {0x28, 0xc9, 0xb7}}, {{0x72, 0xd5, 0xfd}, {0x2a, 0x9e, 0xf1}},
		{{0xff, 0xa8, 0xa8}, {0xff, 0x71, 0x9a}},
	}
)

// nameTones are the colours of names on a background; each sender keeps one.
func nameTones(background tone) [7]tone {
	if background.light() {
		return onLight
	}
	return onDark
}

// wallpaper returns the colours behind a bubble, from the center to the edges,
// and the strength of the pattern on them. A dark bubble gets a darker
// backdrop, a light one a pastel, because a darkened white looks like mud.
func wallpaper(bubble tone) (center, edge tone, pattern float64) {
	if !bubble.light() {
		return bubble.shade(-0.35), bubble.shade(-0.6), 0.22
	}
	h, s, _ := bubble.hsl()
	if s < 0.08 {
		h, s = 207.0/360, 0.45 // Blue instead of grey.
	} else {
		s = min(1, max(s*1.8, 0.35))
	}
	return fromHSL(h, s, 0.8), fromHSL(h, s, 0.62), 0.18
}
