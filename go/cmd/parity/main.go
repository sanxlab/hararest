// Command parity proves that the Go server answers like the Node server it
// replaces. It runs both next to a stand-in for the internet, sends them the
// same requests and compares their answers, the requests they make to
// providers, and the programs they start. It runs in the Node image; see
// parity.sh.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// file is one JSON file in testdata.
type file struct {
	Env       map[string]string // Extra settings for both servers.
	Ignore    map[string]string // Like that of a scenario, for all of them.
	Scenarios []scenario
}

type scenario struct {
	Name     string
	Fresh    bool // Restart both servers first, for example to empty a cache.
	Upstream []answer
	Programs []program
	Requests []request
	// What may differ, with the reason: paths of JSON values such as
	// "data.expiresAt" or "data.items.*.id", "body", "header Retry-After",
	// "requests" for what a server asks of providers and programs, or "yt-dlp"
	// for how it runs that program.
	Ignore map[string]string
}

func main() {
	log.SetFlags(0)
	if name := filepath.Base(os.Args[0]); name != "parity" {
		runProgram(name, os.Args[1:])
		return
	}
	if len(os.Args) < 2 {
		log.Fatal("usage: parity <scenario file or name of one scenario>…")
	}
	internet := newInternet()
	servers := []*server{
		{name: "node", port: 21001, command: []string{"node", "dist/server.js"}, internet: internet},
		{name: "go", port: 21002, command: []string{"/parity/hararest"}, internet: internet},
	}
	defer func() {
		for _, server := range servers {
			server.stop()
		}
	}()
	same, different := 0, 0
	for _, path := range os.Args[1:] {
		content, err := os.ReadFile(path)
		if err != nil {
			log.Fatal(err)
		}
		var tests file
		decoder := json.NewDecoder(strings.NewReader(string(content)))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&tests); err != nil {
			log.Fatalf("%s: %v", path, err)
		}
		internet.directory = filepath.Dir(path)
		for i, scenario := range tests.Scenarios {
			if scenario.Ignore == nil {
				scenario.Ignore = map[string]string{}
			}
			maps.Copy(scenario.Ignore, tests.Ignore)
			if i == 0 || scenario.Fresh {
				for _, server := range servers {
					server.restart(tests.Env)
				}
			}
			for _, problem := range run(scenario, servers, internet) {
				if problem == "" {
					same++
					continue
				}
				different++
				fmt.Printf("DIFFERENT %s: %s: %s\n", strings.TrimSuffix(filepath.Base(path), ".json"), scenario.Name, problem)
			}
		}
	}
	fmt.Printf("%d requests answered the same, %d differently\n", same, different)
	if different > 0 {
		os.Exit(1)
	}
}

// run returns a line per request: empty when both servers did the same.
func run(scenario scenario, servers []*server, internet *internet) []string {
	outcomes := make([][]outcome, len(servers))
	for i, server := range servers {
		internet.start(server, scenario)
		for _, request := range scenario.Requests {
			outcomes[i] = append(outcomes[i], server.send(request))
		}
	}
	var results []string
	for i, request := range scenario.Requests {
		title := request.Name
		if title == "" {
			title = request.Path
		}
		if problem := compare(outcomes[0][i], outcomes[1][i], scenario.Ignore); problem != "" {
			results = append(results, title+"\n"+problem)
		} else {
			results = append(results, "")
		}
	}
	return results
}

func wait(limit time.Duration, ready func() bool) bool {
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ready() {
			return true
		}
	}
	return false
}
