//go:build cgo

package quote

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image/png"
	"log/slog"
	"math"
	"os"
	"path/filepath"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/canvas"
	"github.com/sanxlab/hararest/go/internal/emoji"
	"github.com/sanxlab/hararest/go/internal/picture"
)

const (
	stickerSize   = 512
	stickerMargin = 75   // Under the bubbles.
	maxHeight     = 2048 // A taller quote is no sticker.
	storyWidth    = 720
	storyHeight   = 1280
	storyMargin   = 110
	photoSize     = 1024       // Larger photos lose pixels nobody would see.
	photoPixels   = 16_000_000 // Larger photos are refused.
	watermark     = "@QuotLyBot"
)

// sketch holds what drawing one picture needs.
type sketch struct {
	canvas.Studio
	ruler    *canvas.Canvas // Measures texts.
	emojis   *emoji.Set
	pictures map[*emoji.Emoji]*canvas.Canvas
}

func newSketch(emojis *emoji.Set) *sketch {
	s := &sketch{emojis: emojis, pictures: map[*emoji.Emoji]*canvas.Canvas{}}
	s.ruler = s.New(1, 1)
	return s
}

// emojiPicture returns the picture of an emoji, or nil when there is none.
func (s *sketch) emojiPicture(e *emoji.Emoji) *canvas.Canvas {
	picture, known := s.pictures[e]
	if !known {
		if data, err := e.Picture(); err == nil {
			if decoded, err := png.Decode(bytes.NewReader(data)); err == nil {
				picture = s.FromPicture(decoded, 0)
			}
		}
		s.pictures[e] = picture
	}
	return picture
}

// photo reads a picture from the internet; nil when there is none.
func (s *sketch) photo(data []byte) (*canvas.Canvas, error) {
	if data == nil {
		return nil, nil
	}
	decoded, err := picture.Decode(data, photoPixels, "gif", "jpeg", "png", "webp")
	if errors.Is(err, picture.ErrFormat) {
		return nil, apperr.New(400, "Quote images must be PNG, JPEG, WebP, or GIF.")
	} else if err != nil {
		return nil, err
	}
	return s.FromPicture(picture.Upright(decoded.Image, decoded.Orientation), photoSize), nil
}

// draw turns a payload with its photos into a picture.
func (s *Service) draw(ctx context.Context, p *payload) (*result, error) {
	sketch := newSketch(s.emojis)
	defer sketch.Close()
	quote, err := sketch.conversation(ctx, p)
	if err != nil {
		return nil, err
	}

	answer := &result{Type: p.Type}
	webp := false
	background := parseTone(p.Background)
	switch {
	case p.Type == "image":
		quote = sketch.postcard(quote, background, p.Scale, s.assets)
	case p.Type == "stories":
		quote = sketch.story(quote, background, p.Scale, s.assets)
	case quote.Height > maxHeight:
		answer.Type = "png"
	default:
		quote, webp = sketch.sticker(quote), p.Format == "webp"
	}
	if err := quote.Err(); err != nil {
		return nil, err
	}

	var data []byte
	if webp {
		data, err = canvas.EncodeWebP(quote.Picture())
	} else {
		var file bytes.Buffer
		err = png.Encode(&file, quote.Picture())
		data = file.Bytes()
	}
	answer.Image, answer.Width, answer.Height = base64.StdEncoding.EncodeToString(data), quote.Width, quote.Height
	return answer, err
}

// conversation draws the messages below each other.
func (s *sketch) conversation(ctx context.Context, p *payload) (*canvas.Canvas, error) {
	bubbles := make([]*canvas.Canvas, len(p.Messages))
	tops := make([]float64, len(p.Messages))
	width, height := 0, 0.0
	for i := range p.Messages {
		m := &p.Messages[i]
		b := &bubble{sketch: s, message: m, scale: p.Scale, follows: i > 0 && p.Messages[i-1].ID == m.ID, precedes: i+1 < len(p.Messages) && p.Messages[i+1].ID == m.ID}
		var err error
		if b.photo, err = s.photo(m.photo); err != nil && apperr.Status(err) < 500 {
			return nil, err // Any other failure leaves the initials of the sender.
		}
		if b.media, err = s.photo(m.media); err != nil {
			return nil, unreadable(err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if b.follows {
			height += 2 * p.Scale
		} else if i > 0 {
			height += 6 * p.Scale
		}
		bubbles[i], tops[i] = b.draw(p), height
		width, height = max(width, bubbles[i].Width), height+float64(bubbles[i].Height)
	}
	if len(bubbles) == 1 {
		return bubbles[0], nil
	}
	all := s.New(float64(width), height)
	for i, bubble := range bubbles {
		all.Draw(bubble, 0, tops[i], canvas.Drawing{})
	}
	return all, nil
}

// sticker scales a quote to the size of a sticker, with free space below it.
func (s *sketch) sticker(quote *canvas.Canvas) *canvas.Canvas {
	quote = s.scaled(quote, stickerSize, stickerSize)
	padded := s.New(float64(quote.Width), float64(quote.Height+stickerMargin))
	padded.Draw(quote, 0, 0, canvas.Drawing{})
	return s.scaled(padded, stickerSize, stickerSize)
}

// scaled makes a picture as large as fits into a box.
func (s *sketch) scaled(picture *canvas.Canvas, width, height float64) *canvas.Canvas {
	scale := min(width/float64(picture.Width), height/float64(picture.Height))
	if scale == 1 {
		return picture
	}
	return s.Resize(picture, scale)
}

var pictureShadow = &canvas.Shadow{Color: black.Alpha(0.5), Blur: 13, X: 8, Y: 8}

// postcard puts a quote on a wallpaper of its own size.
func (s *sketch) postcard(quote *canvas.Canvas, background tone, scale float64, assets string) *canvas.Canvas {
	out := s.New(float64(quote.Width)+95*scale, float64(quote.Height)+75*scale)
	s.wallpaper(out, background, assets)
	out.Draw(quote, 95*scale/2, 75*scale/2, canvas.Drawing{Shadow: pictureShadow})
	out.Text(black.Alpha(0.3), watermark, canvas.Font{Size: 8 * scale}, float64(out.Width-25), float64(out.Height-25), canvas.Right, false)
	return out
}

// story puts a quote in the middle of a tall screen.
func (s *sketch) story(quote *canvas.Canvas, background tone, scale float64, assets string) *canvas.Canvas {
	out := s.New(storyWidth, storyHeight)
	s.wallpaper(out, background, assets)
	const width, height = storyWidth - 2*storyMargin, storyHeight - 2*storyMargin
	if quote.Width > width || quote.Height > height {
		quote = s.scaled(quote, width, height)
	}
	out.Draw(quote, float64((storyWidth-quote.Width)/2), float64((storyHeight-quote.Height)/2), canvas.Drawing{Shadow: pictureShadow})
	out.Translate(70, storyHeight/2)
	out.Rotate(-math.Pi / 2)
	out.Text(black.Alpha(0.4), watermark, canvas.Font{Size: 16 * scale}, 0, 0, canvas.Center, false)
	return out
}

// wallpaper covers a canvas with colours that suit the bubbles, and a pattern.
func (s *sketch) wallpaper(out *canvas.Canvas, background tone, assets string) {
	center, edge, strength := wallpaper(background)
	width, height := float64(out.Width), float64(out.Height)
	out.FillRect(canvas.Gradient{X0: width / 2, Y0: height / 2, Radius: width / 2, From: center.color(), To: edge.color()}, 0, 0, width, height)

	data, err := os.ReadFile(filepath.Join(assets, "pattern.png"))
	if err != nil {
		slog.Error("Quotes have no wallpaper pattern", "error", err)
		return
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		slog.Error("Quotes have no wallpaper pattern", "error", err)
		return
	}
	pattern := s.FromPicture(decoded, 0)
	faint := s.New(float64(pattern.Width), float64(pattern.Height))
	faint.Draw(pattern, 0, 0, canvas.Drawing{Alpha: strength})
	out.FillRect(canvas.Tiles{Canvas: faint}, 0, 0, width, height)
}
