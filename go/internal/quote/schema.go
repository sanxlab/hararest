package quote

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/web"
)

// payload is a request for a picture.
type payload struct {
	Type, Format, Background string
	Width, Height            int
	Scale                    float64
	Messages                 []message
}

type message struct {
	ID           int64 // Of the sender, like Name and Photo.
	Name, Text   string
	Entities     []entity
	Avatar       bool
	Photo, Media string // Addresses of pictures.
	Reply        *reply

	photo, media []byte
}

type reply struct {
	ID         int64
	Name, Text string
	Entities   []entity
}

// entity is a style for a part of a text, counted in UTF-16 units.
type entity struct {
	Type           string
	Offset, Length int
}

var entityTypes = []string{"bold", "italic", "underline", "strikethrough", "code", "pre", "spoiler", "blockquote", "url", "text_link"}

const (
	maxPixels     = 8_000_000
	maxCharacters = 8000
	maxSafe       = 1<<53 - 1 // The largest whole number of JavaScript.
)

// parse reads and checks a payload.
func parse(body []byte) (*payload, error) {
	var value any = missing{}
	if body != nil {
		if err := json.Unmarshal(body, &value); err != nil {
			return nil, apperr.New(400, "Invalid quote payload: invalid JSON")
		}
	}
	c := &checker{}
	p := c.payload(value)
	if c.problem != "" {
		return nil, apperr.New(400, "Invalid quote payload: "+c.problem)
	}
	for i := range len(p.Messages) - 1 {
		if p.Messages[i].ID == p.Messages[i+1].ID {
			p.Messages[i].Avatar = false // Only the last message of a sender shows it.
		}
	}
	return p, nil
}

// checker reads a payload value by value and keeps the first problem, in the
// words of the library that did this for the Node version.
type checker struct{ problem string }

func (c *checker) payload(value any) *payload {
	fields := c.object(value)
	p := &payload{
		Type:       c.option(fields.or("type", "quote"), "quote", "image", "stories"),
		Format:     c.option(fields.or("format", "png"), "png", "webp"),
		Background: c.color(fields.or("backgroundColor", "#FFFFFF")),
		Width:      int(c.number(fields.or("width", 512.0), "number", 128, 768, true)),
		Height:     int(c.number(fields.or("height", 512.0), "number", 128, 768, true)),
		Scale:      c.number(fields.or("scale", 2.0), "number", 1, 3, false),
	}
	characters := 0
	for _, item := range c.list(fields.get("messages")) {
		m := c.message(item)
		characters += web.Length(m.Text)
		if m.Reply != nil {
			characters += web.Length(m.Reply.Text)
		}
		p.Messages = append(p.Messages, m)
	}
	c.count(len(p.Messages), 1, 4)
	c.known(fields, "type", "format", "backgroundColor", "width", "height", "scale", "messages")
	if float64(p.Width*p.Height*len(p.Messages))*p.Scale*p.Scale > maxPixels {
		c.fail("Quote canvas dimensions exceed the rendering budget.")
	}
	if characters > maxCharacters {
		c.fail("Total message text exceeds %d characters.", maxCharacters)
	}
	return p
}

func (c *checker) message(value any) message {
	fields := c.object(value)
	m := message{Text: c.text(fields.or("text", ""), 4096), Entities: c.entities(fields), Avatar: c.boolean(fields.or("avatar", true))}
	from := c.object(fields.get("from"))
	m.ID = int64(c.number(from.get("id"), "int", -maxSafe, maxSafe, true))
	m.Name = c.text(from.get("name"), 200)
	photo := c.object(from.or("photo", map[string]any{}))
	m.Photo = c.address(photo.or("url", ""))
	c.known(photo, "url")
	c.known(from, "id", "name", "photo")
	if value := fields.get("media"); value != (missing{}) {
		media := c.object(value)
		if m.Media = c.address(media.get("url")); m.Media == "" {
			c.fail("Invalid input")
		}
		c.known(media, "url")
	}
	if value := fields.get("replyMessage"); value != (missing{}) {
		fields := c.object(value)
		m.Reply = &reply{
			Text: c.text(fields.or("text", ""), 4096), Entities: c.entities(fields),
			Name: c.text(fields.get("name"), 200), ID: int64(c.number(fields.or("chatId", 0.0), "int", -maxSafe, maxSafe, true)),
		}
		c.known(fields, "text", "entities", "name", "chatId")
	}
	c.known(fields, "text", "entities", "avatar", "from", "media", "replyMessage")

	if strings.TrimSpace(m.Text) == "" && m.Media == "" {
		c.fail("A message needs text or an image.")
	}
	c.within(m.Entities, m.Text)
	if m.Reply != nil {
		c.within(m.Reply.Entities, m.Reply.Text)
	}
	return m
}

func (c *checker) entities(fields object) []entity {
	value := fields.or("entities", nil)
	if value == nil {
		return nil
	}
	var entities []entity
	for _, item := range c.list(value) {
		fields := c.object(item)
		entities = append(entities, entity{
			Type:   c.option(fields.get("type"), entityTypes...),
			Offset: int(c.number(fields.get("offset"), "number", 0, 4096, true)),
			Length: int(c.number(fields.get("length"), "number", 1, 4096, true)),
		})
		c.text(fields.or("url", ""), 2048)
	}
	c.count(len(entities), 0, 100)
	return entities
}

func (c *checker) within(entities []entity, text string) {
	for _, entity := range entities {
		if entity.Offset+entity.Length > web.Length(text) {
			c.fail("Entity offsets must fit the UTF-16 text length.")
		}
	}
}

func (c *checker) address(value any) string {
	text := c.text(value, 4096)
	if text == "" {
		return ""
	}
	target, err := netguard.ParseURL(text)
	if err != nil || target.User != nil || !slices.Contains([]string{"http:", "https:", "http:80", "https:443"}, target.Scheme+":"+target.Port()) {
		c.fail("Images must use an HTTP(S) URL without credentials or a custom port.")
	}
	return text
}

var hexColor = regexp.MustCompile("^#[0-9a-fA-F]{6}$")

func (c *checker) color(value any) string {
	text, ok := value.(string)
	if !ok {
		c.expected("string", value)
	} else if !hexColor.MatchString(text) {
		c.fail("Invalid string: must match pattern /%s/", hexColor)
	}
	return text
}

func (c *checker) fail(format string, args ...any) {
	if c.problem == "" {
		c.problem = fmt.Sprintf(format, args...)
	}
}

func (c *checker) expected(kind string, value any) {
	received := "object"
	switch value.(type) {
	case missing:
		received = "undefined"
	case nil:
		received = "null"
	case string:
		received = "string"
	case float64:
		received = "number"
	case bool:
		received = "boolean"
	case []any:
		received = "array"
	}
	c.fail("Invalid input: expected %s, received %s", kind, received)
}

// missing stands for a value that was not sent.
type missing struct{}

type object map[string]any

func (o object) or(name string, fallback any) any {
	if value, ok := o[name]; ok {
		return value
	}
	return fallback
}

func (o object) get(name string) any { return o.or(name, missing{}) }

func (c *checker) object(value any) object {
	fields, ok := value.(map[string]any)
	if !ok {
		c.expected("object", value)
	}
	return fields
}

// known refuses fields that nothing reads.
func (c *checker) known(fields object, names ...string) {
	var unknown []string
	for name := range fields {
		if !slices.Contains(names, name) {
			unknown = append(unknown, strconv.Quote(name))
		}
	}
	slices.Sort(unknown)
	switch len(unknown) {
	case 0:
	case 1:
		c.fail("Unrecognized key: %s", unknown[0])
	default:
		c.fail("Unrecognized keys: %s", strings.Join(unknown, ", "))
	}
}

func (c *checker) list(value any) []any {
	items, ok := value.([]any)
	if !ok {
		c.expected("array", value)
	}
	return items
}

func (c *checker) count(count, least, most int) {
	if count < least {
		c.fail("Too small: expected array to have >=%d items", least)
	} else if count > most {
		c.fail("Too big: expected array to have <=%d items", most)
	}
}

func (c *checker) text(value any, limit int) string {
	text, ok := value.(string)
	if !ok {
		c.expected("string", value)
	} else if utf8.RuneCountInString(text) > limit {
		c.fail("Too big: expected string to have <=%d characters", limit)
	}
	return text
}

func (c *checker) boolean(value any) bool {
	answer, ok := value.(bool)
	if !ok {
		c.expected("boolean", value)
	}
	return answer
}

func (c *checker) number(value any, kind string, least, most float64, whole bool) float64 {
	number, ok := value.(float64)
	switch {
	case !ok:
		c.expected("number", value)
	case whole && number != math.Trunc(number):
		c.fail("Invalid input: expected int, received number")
	case number < least:
		c.fail("Too small: expected %s to be >=%.0f", kind, least)
	case number > most:
		c.fail("Too big: expected %s to be <=%.0f", kind, most)
	}
	return number
}

func (c *checker) option(value any, options ...string) string {
	text, _ := value.(string)
	if !slices.Contains(options, text) {
		c.fail(`Invalid option: expected one of "%s"`, strings.Join(options, `"|"`))
	}
	return text
}
