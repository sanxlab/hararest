package youtube

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"unicode/utf16"
)

const maxTagSize = 0x0fffffff // Four bytes of seven bits.

// embed puts lyrics in front of the ID3 tag of an MP3 file and leaves the rest
// as it is: older FFmpeg builds can write a custom TXXX frame instead of real
// lyrics. Players that know SYLT read the times there, others may parse the LRC
// text in USLT. It is false for a tag it does not know and when the file would
// get larger than maxBytes.
func embed(file string, words *lyrics, maxBytes int64) (bool, error) {
	source, err := os.Open(file)
	if err != nil {
		return false, err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return false, err
	}
	header := make([]byte, 10)
	if _, err := io.ReadFull(source, header); err != nil {
		return false, err
	}
	rest, oldSize, total := io.Reader(source), 0, info.Size()
	if bytes.HasPrefix(header, []byte("ID3")) {
		// yt-dlp writes ordinary v2.3 and v2.4 tags. Leave all others intact.
		size, valid := readSize(header[6:])
		if version := header[3]; version != 3 && version != 4 || header[5] != 0 || !valid || int64(size)+10 > info.Size() {
			return false, nil
		}
		oldSize = size
	} else {
		rest = io.MultiReader(bytes.NewReader(header), source)
		header = []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 0}
		total += int64(len(header))
	}
	added := frames(words, header[3])
	size := oldSize + len(added)
	if size > maxTagSize || total+int64(len(added)) > maxBytes {
		return false, nil
	}
	copy(header[6:], sevenBits(size))
	return true, rewrite(file, io.MultiReader(bytes.NewReader(header), bytes.NewReader(added), rest))
}

// rewrite replaces a file in one step, so a failure leaves the old one.
func rewrite(file string, content io.Reader) error {
	temporary := file + ".lyrics.mp3" // The clean-up of a failed download finds it by this name.
	defer os.Remove(temporary)
	target, err := os.OpenFile(temporary, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(target, content)
	if err = errors.Join(err, target.Close()); err != nil {
		return err
	}
	return os.Rename(temporary, file)
}

func frames(words *lyrics, version byte) []byte {
	const (
		language     = "\x01und" // UTF-16 in an unknown language.
		noDescriptor = "\xff\xfe\x00\x00"
	)
	text := append([]byte(language+noDescriptor), utf16Text(words.text)...)
	added := frame("USLT", text, version)
	if !words.timed() {
		return added
	}
	timed := []byte(language + "\x02\x01" + noDescriptor) // Times in milliseconds; the text is lyrics.
	for _, line := range words.lines {
		timed = append(timed, utf16Text(line.text)...)
		timed = append(timed, 0, 0)
		timed = binary.BigEndian.AppendUint32(timed, uint32(line.at))
	}
	return append(added, frame("SYLT", timed, version)...)
}

func frame(name string, body []byte, version byte) []byte {
	size := sevenBits(len(body))
	if version == 3 {
		size = binary.BigEndian.AppendUint32(nil, uint32(len(body)))
	}
	whole := append([]byte(name), size...)
	whole = append(whole, 0, 0) // No flags.
	return append(whole, body...)
}

// utf16Text is little-endian with a byte order mark.
func utf16Text(text string) []byte {
	encoded := []byte{0xff, 0xfe}
	for _, unit := range utf16.Encode([]rune(text)) {
		encoded = binary.LittleEndian.AppendUint16(encoded, unit)
	}
	return encoded
}

// sevenBits writes a size without using the highest bit of any byte, so
// players cannot mistake it for the start of audio.
func sevenBits(size int) []byte {
	return []byte{byte(size >> 21 & 127), byte(size >> 14 & 127), byte(size >> 7 & 127), byte(size & 127)}
}

func readSize(written []byte) (size int, valid bool) {
	for _, part := range written {
		if part > 127 {
			return 0, false
		}
		size = size<<7 | int(part)
	}
	return size, true
}
