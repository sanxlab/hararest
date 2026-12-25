package youtube

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const (
	maxLyricsBytes = 64 << 10
	maxLyricsLines = 4000

	blank = `[\s\v\p{Z}\x{FEFF}]` // What \s means in JavaScript.
)

var (
	// Times at the start of a line, like [01:02.345]. A line may have several.
	stamps    = regexp.MustCompile(`^(?:` + blank + `*\[\d{1,3}:\d{2}(?:\.\d{1,3})?\])+`)
	stamp     = regexp.MustCompile(`\[(\d+):(\d{2})(?:\.(\d{1,3}))?\]`)
	lineBreak = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\x00", "")
)

// clean leaves only plain line breaks and no blanks around the text.
func clean(text string) string { return trim(lineBreak.Replace(text)) }

func trim(text string) string {
	return strings.TrimFunc(text, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
}

// timeline collects the lines of a song and refuses what cannot belong to it.
// A wrong time means that the lyrics are for another recording.
type timeline struct {
	duration float64 // Seconds.
	lines    []timedLine
	size     int
}

// add puts text at each of the times. It is false when a time is invalid or
// after the end of the song, or when the lyrics get too long.
func (t *timeline) add(times, text string) bool {
	for _, parts := range stamp.FindAllStringSubmatch(times, -1) {
		minutes, _ := strconv.Atoi(parts[1])
		seconds, _ := strconv.Atoi(parts[2])
		milliseconds, _ := strconv.Atoi((parts[3] + "000")[:3])
		at := minutes*60_000 + seconds*1000 + milliseconds
		if seconds >= 60 || !t.put(at, text) {
			return false
		}
	}
	return true
}

func (t *timeline) put(at int, text string) bool {
	t.size += len(text)
	if at < 0 || float64(at) > (t.duration+2)*1000 || t.size > maxLyricsBytes || len(t.lines) == maxLyricsLines {
		return false
	}
	t.lines = append(t.lines, timedLine{at, text})
	return true
}

// moments counts the different times at which something is sung.
func (t *timeline) moments() int {
	times := map[int]bool{}
	for _, line := range t.lines {
		if line.text != "" {
			times[line.at] = true
		}
	}
	return len(times)
}

func (t *timeline) sorted() []timedLine {
	slices.SortStableFunc(t.lines, func(a, b timedLine) int { return a.at - b.at })
	return t.lines
}

// lyrics writes the lines as LRC. It is false when that gets too long.
func (t *timeline) lyrics() (*lyrics, bool) {
	var text strings.Builder
	for i, line := range t.sorted() {
		if i > 0 {
			text.WriteByte('\n')
		}
		fmt.Fprintf(&text, "[%02d:%02d.%03d]%s", line.at/60_000, line.at/1000%60, line.at%1000, line.text)
	}
	return &lyrics{text.String(), t.lines}, text.Len() <= maxLyricsBytes
}
