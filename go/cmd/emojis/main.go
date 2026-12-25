// Command emojis builds the picture file of the quote renderer:
//
//	emojis <output.zip> <source.json.gz>...
package main

import (
	"log"
	"os"

	"github.com/sanxlab/hararest/go/internal/emoji"
)

func main() {
	if len(os.Args) < 3 {
		log.Fatal("usage: emojis <output.zip> <source.json.gz>...")
	}
	if err := emoji.Pack(os.Args[1], os.Args[2:]...); err != nil {
		log.Fatal(err)
	}
}
