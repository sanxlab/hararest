// Package emoji finds emojis in texts and holds their pictures.
package emoji

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	extension         = ".png"
	variationSelector = 0xfe0f // Asks for the colourful form of a character.
	longest           = 16     // Characters in the longest emoji, with room to spare.
)

// Set is a file of pictures, one for every known emoji.
type Set struct {
	file   *zip.ReadCloser
	emojis map[string]*Emoji // Their names leave out variation selectors.
	starts map[rune]bool
}

// Emoji is one emoji of a Set.
type Emoji struct{ file *zip.File }

// Match is an emoji in a text: the characters from Start up to End.
type Match struct {
	*Emoji
	Start, End int
}

// Open reads a file written by Pack. The pictures stay on disk.
func Open(path string) (*Set, error) {
	file, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	set := &Set{file: file, emojis: make(map[string]*Emoji, len(file.File)), starts: map[rune]bool{}}
	for _, entry := range file.File {
		characters, err := decode(strings.TrimSuffix(entry.Name, extension))
		if err != nil {
			file.Close()
			return nil, err
		}
		set.emojis[name(characters)] = &Emoji{entry}
		set.starts[characters[0]] = true
	}
	return set, nil
}

func (s *Set) Close() error { return s.file.Close() }

// decode reads hexadecimal code points such as 1f469-200d-1f4bb.
func decode(code string) ([]rune, error) {
	var characters []rune
	for part := range strings.SplitSeq(code, "-") {
		character, err := strconv.ParseUint(part, 16, 21)
		if err != nil {
			return nil, fmt.Errorf("emoji %q: %w", code, err)
		}
		characters = append(characters, rune(character))
	}
	return characters, nil
}

func name(characters []rune) string {
	return strings.ReplaceAll(string(characters), string(rune(variationSelector)), "")
}

// Find returns the emojis of a text in their order, each as long as possible.
func (s *Set) Find(text []rune) []Match {
	var matches []Match
	for start := 0; start < len(text); start++ {
		if !s.starts[text[start]] {
			continue
		}
		var match Match
		for end := start + 1; end <= min(len(text), start+longest); end++ {
			if emoji := s.emojis[name(text[start:end])]; emoji != nil {
				match = Match{emoji, start, end}
			}
		}
		if match.Emoji != nil {
			matches = append(matches, match)
			start = match.End - 1
		}
	}
	return matches
}

// ErrNoPicture means that only the name of an emoji is known.
var ErrNoPicture = errors.New("this emoji has no picture")

// Picture returns a PNG.
func (e *Emoji) Picture() ([]byte, error) {
	if e.file.UncompressedSize64 == 0 {
		return nil, ErrNoPicture
	}
	reader, err := e.file.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}
