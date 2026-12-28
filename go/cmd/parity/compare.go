package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Headers that depend on the clock, the connection or the client's budget.
var volatileHeaders = []string{"Date", "Connection", "Keep-Alive", "Ratelimit-Reset", "Last-Modified", "Transfer-Encoding"}

// compare describes how two outcomes differ, or returns "".
func compare(node, port outcome, ignore map[string]string) string {
	var problems []string
	report := func(what, a, b string) {
		problems = append(problems, fmt.Sprintf("  %s\n    node: %s\n    go:   %s", what, shorten(a), shorten(b)))
	}
	if len(node.answers) != len(port.answers) {
		report("number of answers", strconv.Itoa(len(node.answers)), strconv.Itoa(len(port.answers)))
	}
	for i := range min(len(node.answers), len(port.answers)) {
		a, b := node.answers[i], port.answers[i]
		if a.status != b.status {
			report("status", fmt.Sprint(a.status, " ", a.body), fmt.Sprint(b.status, " ", b.body))
			continue
		}
		bodies := compareBodies(a.body, b.body, ignore)
		for _, difference := range bodies {
			report(difference[0], difference[1], difference[2])
		}
		names := map[string]bool{}
		for name := range a.headers {
			names[name] = true
		}
		for name := range b.headers {
			names[name] = true
		}
		sorted := make([]string, 0, len(names))
		for name := range names {
			sorted = append(sorted, name)
		}
		sort.Strings(sorted)
		for _, name := range sorted {
			if slices.Contains(volatileHeaders, name) || a.headers[name] == b.headers[name] ||
				((name == "Etag" || name == "Content-Length") && (a.body == "" || a.body != b.body)) || ignore["header "+name] != "" {
				continue
			}
			report("header "+name, a.headers[name], b.headers[name])
		}
	}
	ignored := func(request string) bool {
		return ignore["requests"] != "" || ignore["yt-dlp"] != "" && strings.HasPrefix(request, "RUN yt-dlp ")
	}
	for _, request := range missing(node.asked, port.asked) {
		if !ignored(request) {
			problems = append(problems, "  only node did: "+shorten(request))
		}
	}
	for _, request := range missing(port.asked, node.asked) {
		if !ignored(request) {
			problems = append(problems, "  only go did:   "+shorten(request))
		}
	}
	return strings.Join(problems, "\n")
}

func missing(all, from []string) []string {
	from = slices.Clone(from)
	var result []string
	for _, item := range all {
		if i := slices.Index(from, item); i >= 0 {
			from = slices.Delete(from, i, i+1)
		} else {
			result = append(result, item)
		}
	}
	return result
}

// compareBodies returns {what, node's value, go's value} for each difference.
func compareBodies(a, b string, ignore map[string]string) [][3]string {
	if a == b || ignore["body"] != "" {
		return nil
	}
	var left, right any
	if json.Unmarshal([]byte(a), &left) != nil || json.Unmarshal([]byte(b), &right) != nil {
		return [][3]string{{"body", a, b}}
	}
	var differences [][3]string
	ignored := false
	var walk func(path string, left, right any)
	walk = func(path string, left, right any) {
		for pattern := range ignore {
			if matches(strings.Split(pattern, "."), strings.Split(path, ".")) {
				ignored = true
				return
			}
		}
		switch one := left.(type) {
		case map[string]any:
			if other, ok := right.(map[string]any); ok {
				keys := map[string]bool{}
				for key := range one {
					keys[key] = true
				}
				for key := range other {
					keys[key] = true
				}
				for key := range keys {
					first, inFirst := one[key]
					second, inSecond := other[key]
					if !inFirst || !inSecond {
						differences = append(differences, [3]string{join(path, key), describe(first, inFirst), describe(second, inSecond)})
						continue
					}
					walk(join(path, key), first, second)
				}
				return
			}
		case []any:
			if other, ok := right.([]any); ok {
				if len(one) != len(other) {
					differences = append(differences, [3]string{path + " (length)", strconv.Itoa(len(one)), strconv.Itoa(len(other))})
				}
				for i := range min(len(one), len(other)) {
					walk(join(path, strconv.Itoa(i)), one[i], other[i])
				}
				return
			}
		}
		if !reflect.DeepEqual(left, right) {
			differences = append(differences, [3]string{path, describe(left, true), describe(right, true)})
		}
	}
	walk("", left, right)
	if len(differences) == 0 && !ignored {
		return [][3]string{{"order or notation of the JSON", a, b}}
	}
	slices.SortFunc(differences, func(a, b [3]string) int { return strings.Compare(a[0], b[0]) })
	return differences
}

func matches(pattern, path []string) bool {
	if len(pattern) != len(path) {
		return false
	}
	for i := range pattern {
		if pattern[i] != "*" && pattern[i] != path[i] {
			return false
		}
	}
	return true
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func describe(value any, exists bool) string {
	if !exists {
		return "(missing)"
	}
	text, _ := json.Marshal(value)
	return string(text)
}

func shorten(text string) string {
	if characters := []rune(text); len(characters) > 700 {
		return string(characters[:500]) + fmt.Sprintf(" …(%d more characters)… ", len(characters)-600) + string(characters[len(characters)-100:])
	}
	return text
}
