package emoji

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
)

var signature = []byte("\x89PNG\r\n\x1a\n")

// Pack writes the emojis of the sources to a file for Open. A source is
// compressed JSON with a base64 picture for every code, as the quote renderer
// of the Node version ships them. The first picture of an emoji wins; some are
// web pages by mistake and do not count.
func Pack(path string, sources ...string) error {
	pictures := map[string][]byte{}
	for _, source := range sources {
		images, err := read(source)
		if err != nil {
			return fmt.Errorf("%s: %w", source, err)
		}
		for code, image := range images {
			if !bytes.HasPrefix(image, signature) {
				image = nil
			}
			if len(pictures[code]) == 0 {
				pictures[code] = image
			}
		}
	}

	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	archive := zip.NewWriter(file)
	for _, code := range slices.Sorted(maps.Keys(pictures)) {
		// PNGs are compressed already.
		entry, err := archive.CreateHeader(&zip.FileHeader{Name: code + extension, Method: zip.Store})
		if err != nil {
			return err
		}
		if _, err := entry.Write(pictures[code]); err != nil {
			return err
		}
	}
	if err := archive.Close(); err != nil {
		return err
	}
	return file.Close()
}

func read(source string) (map[string][]byte, error) {
	file, err := os.Open(source)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.NewDecoder(reader).Decode(&fields); err != nil {
		return nil, err
	}
	if images, ok := fields["images"]; ok { // The newer source also says where it comes from.
		clear(fields)
		if err := json.Unmarshal(images, &fields); err != nil {
			return nil, err
		}
	}
	pictures := make(map[string][]byte, len(fields))
	for code, field := range fields {
		var text string
		if err := json.Unmarshal(field, &text); err != nil {
			return nil, fmt.Errorf("emoji %s: %w", code, err)
		}
		if pictures[code], err = base64.StdEncoding.DecodeString(text); err != nil {
			return nil, fmt.Errorf("emoji %s: %w", code, err)
		}
	}
	return pictures, nil
}
