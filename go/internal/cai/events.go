package cai

import (
	"fmt"
	"regexp"
	"slices"
)

// chatCreated is the command of the event that confirms a new chat.
const chatCreated = "create_chat_response"

// spoken reads what a character has said so far in its turn.
func spoken(event any) (words string, final, ok bool) {
	command := at(event, "command")
	if (command != "add_turn" && command != "update_turn") || at(event, "turn", "author", "is_human") == true {
		return "", false, false
	}
	candidates, _ := at(event, "turn", "candidates").([]any)
	if len(candidates) == 0 {
		return "", false, false
	}
	primary, _ := at(event, "turn", "primary_candidate_id").(string)
	choice := slices.IndexFunc(candidates, func(candidate any) bool { return at(candidate, "candidate_id") == primary })
	if choice < 0 {
		choice = len(candidates) - 1
	}
	words, ok = at(candidates[choice], "raw_content").(string)
	return words, at(candidates[choice], "is_final") == true, ok
}

var missingChat = regexp.MustCompile(`(?i)not.?found|does not exist`)

// refusal is the failure an event reports, if it reports one.
func refusal(event any) error {
	switch at(event, "command") {
	case "filter_user_input":
		return fail(filtered, "filter_user_input")
	case "neo_error":
		detail := fmt.Sprint(first(at(event, "comment"), at(event, "error", "message"), at(event, "message"), "neo_error"))
		code := unavailable
		if missingChat.MatchString(detail) {
			code = chatNotFound
		}
		return fail(code, "neo_error: %s", detail)
	}
	return nil
}

// rejection is why the server rejects a frame. For a command, such as one for
// an unknown chat, the message of the error is an event that tells.
func rejection(problem any) error {
	message := fmt.Sprint(first(at(problem, "message"), at(problem, "code")))
	if event, err := decode([]byte(message)); err == nil {
		if reason := refusal(event); reason != nil {
			return reason
		}
	}
	return fail(unavailable, "protocol error: %s", message)
}
