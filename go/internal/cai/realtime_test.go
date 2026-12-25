package cai

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
)

func parse(t *testing.T, frame string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(frame), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestMessages(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.replies = func(call call) {
			own := says(call.chatID(), "halo", true)
			own["turn"].(object)["author"] = object{"author_id": "42", "is_human": true}
			ai.push(own, says(call.chatID(), "Bala", false), says("another-chat", "Bukan", true), says(call.chatID(), " Balasan ", true))
		}
		if result, _ := ai.outcome(t, ai.say(t, chat, "halo <b>")); result != done(`{"reply":"Balasan"}`) {
			t.Errorf("result = %s", result)
		}
		sent := parse(t, ai.frames[2])
		number := func(names ...string) string {
			text, _ := at(sent, append([]string{"rpc", "data"}, names...)...).(string)
			return text
		}
		request, turn, candidate := number("request_id"), number("payload", "turn", "turn_key", "turn_id"), number("payload", "turn", "primary_candidate_id")
		if !chatIDFormat.MatchString(request) || !chatIDFormat.MatchString(turn) || !chatIDFormat.MatchString(candidate) || turn == candidate {
			t.Errorf("numbers = %q, %q, %q", request, turn, candidate)
		}
		want := `{"id":3,"rpc":{"data":{"command":"create_and_generate_turn","payload":{"character_id":"character_1","chat_type":"TYPE_ONE_ON_ONE",` +
			`"num_candidates":1,"selected_language":"","tts_enabled":false,"turn":{"author":{"author_id":"42","is_human":true,"name":"hara"},` +
			`"candidates":[{"candidate_id":"` + candidate + `","raw_content":"halo <b>"}],"primary_candidate_id":"` + candidate + `",` +
			`"turn_key":{"chat_id":"` + chat + `","turn_id":"` + turn + `"}},"user_name":"hara"},"request_id":"` + request + `"},"method":"unused_command"}}`
		if ai.frames[2] != want {
			t.Errorf("command = %s, want %s", ai.frames[2], want)
		}

		ai.outcome(t, ai.say(t, chat, "lagi"))
		if want := []string{"GET neo.character.ai/user/", "GET neo.character.ai/connection/websocket"}; !slices.Equal(ai.requests, want) {
			t.Errorf("two messages asked %q", ai.requests)
		}
	})
}

func TestOutcomesOfMessages(t *testing.T) {
	event := func(command string, more ...any) object {
		event := object{"command": command}
		for i := 0; i < len(more); i += 2 {
			event[more[i].(string)] = more[i+1]
		}
		return event
	}
	unusual := says(chat, "", true)
	unusual["turn"].(object)["primary_candidate_id"] = "missing"
	unusual["turn"].(object)["candidates"] = []any{object{"raw_content": "satu"}, object{"raw_content": "dua", "is_final": true}}
	for name, test := range map[string]struct {
		events []any
		want   string
		took   time.Duration
	}{
		"part of a reply":        {[]any{says(chat, " setengah ", false)}, done(`{"reply":"setengah"}`), 90 * time.Second},
		"silence":                {nil, failed("timeout"), 90 * time.Second},
		"only blanks":            {[]any{says(chat, "  ", false)}, failed("timeout"), 90 * time.Second},
		"empty reply":            {[]any{says(chat, "  ", true)}, failed("unavailable"), 0},
		"last candidate":         {[]any{unusual}, done(`{"reply":"dua"}`), 0},
		"odd events":             {[]any{event("update_turn", "chat_id", chat), event("add_turn", "chat_id", chat, "turn", object{"candidates": "x"}), 5, nil, []any{}, says(chat, "ok", true)}, done(`{"reply":"ok"}`), 0},
		"filtered":               {[]any{event("filter_user_input", "chat_id", chat)}, failed("filtered"), 0},
		"unknown chat":           {[]any{event("neo_error", "chat_id", chat, "comment", "chat does not exist")}, failed("chat_not_found"), 0},
		"not found":              {[]any{event("neo_error", "chat_id", chat, "error", object{"message": "Chat Not_Found"})}, failed("chat_not_found"), 0},
		"other error":            {[]any{event("neo_error", "chat_id", chat, "message", "internal")}, failed("unavailable"), 0},
		"error of another chat":  {[]any{event("neo_error", "chat_id", "another-chat"), says(chat, "ok", true)}, done(`{"reply":"ok"}`), 0},
		"error without a reason": {[]any{event("neo_error", "chat_id", chat)}, failed("unavailable"), 0},
	} {
		t.Run(name, func(t *testing.T) {
			withAI(t, func(t *testing.T, ai *fakeAI) {
				ai.replies = func(call) { ai.push(test.events...) }
				if result, took := ai.outcome(t, ai.say(t, chat, "halo")); result != test.want || took != test.took {
					t.Errorf("%s after %s, want %s after %s", result, took, test.want, test.took)
				}
			})
		})
	}
}

func TestRefusedCommands(t *testing.T) {
	for message, want := range map[any]string{
		`{"command":"neo_error","comment":"not found: 'x': no such chat","error_code":404,"sub_code":null}`: "chat_not_found",
		`{"command":"neo_error","comment":"internal","error_code":500}`:                                     "unavailable",
		`{"command":"filter_user_input"}`:                                                                   "filtered",
		`{"command":"other"}`:                                                                               "unavailable",
		"bad request: not found":                                                                            "unavailable",
		nil:                                                                                                 "unavailable",
	} {
		t.Run(fmt.Sprint(message), func(t *testing.T) {
			withAI(t, func(t *testing.T, ai *fakeAI) {
				ai.accepts = func(call call) any {
					return object{"id": call.number, "error": object{"code": 100, "message": message}}
				}
				if result, took := ai.outcome(t, ai.say(t, chat, "halo")); result != failed(want) || took != 0 {
					t.Errorf("%s after %s, want %s", result, took, failed(want))
				}
				// The socket itself is fine.
				ai.accepts, ai.replies = nil, func(call call) { ai.push(says(call.chatID(), "ok", true)) }
				if result, _ := ai.outcome(t, ai.say(t, chat, "lagi")); result != done(`{"reply":"ok"}`) || len(ai.sockets) != 1 {
					t.Errorf("then %s on socket %d", result, len(ai.sockets))
				}
			})
		})
	}
}

func TestChatsShareASocket(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		other := strings.Replace(chat, "0", "1", 1)
		var waiting []any
		ai.replies = func(call call) {
			if waiting = append(waiting, call.chatID()); len(waiting) == 2 {
				ai.push(says(other, "Balasan B", false), says(chat, "Balasan", false), says(other, "Balasan B akhir", true), says(chat, "Balasan A akhir", true))
			}
		}
		first, second := ai.say(t, chat, "halo a"), ai.say(t, other, "halo b")
		a, _ := ai.outcome(t, first)
		b, _ := ai.outcome(t, second)
		if a != done(`{"reply":"Balasan A akhir"}`) || b != done(`{"reply":"Balasan B akhir"}`) {
			t.Errorf("replies = %s and %s", a, b)
		}
		if want := []string{"GET neo.character.ai/user/", "GET neo.character.ai/connection/websocket"}; !slices.Equal(ai.requests, want) {
			t.Errorf("asked %q", ai.requests)
		}
	})
}

func TestPings(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.replies = func(call call) {
			ai.write(ai.newest(), object{"ping": object{}})
			ai.push(says(call.chatID(), "ok", true))
		}
		ai.outcome(t, ai.say(t, chat, "halo"))
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if pongs := ai.frames[3:]; len(pongs) != 25 || slices.ContainsFunc(pongs, func(frame string) bool { return frame != `{"pong":{}}` }) {
			t.Errorf("frames = %q", pongs)
		}
		if result, _ := ai.outcome(t, ai.say(t, chat, "lagi")); result != done(`{"reply":"ok"}`) || len(ai.sockets) != 1 {
			t.Errorf("then %s on socket %d", result, len(ai.sockets))
		}
	})
}

// A busy server puts several frames into one message, one per line.
func TestFramesInOneMessage(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.replies = func(call call) {
			ai.write(ai.newest(), object{}, pushed(says(call.chatID(), "Bala", false)), pushed(says(call.chatID(), "Balasan", true)))
		}
		if result, _ := ai.outcome(t, ai.say(t, chat, "halo")); result != done(`{"reply":"Balasan"}`) {
			t.Errorf("result = %s", result)
		}
	})
}

func TestBrokenFrames(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.replies = func(call call) {
			for _, message := range []string{"", "{", "null", "[]", `"text"`, `{"id":99}`, `{"id":"3"}`, `{"push":5}`, `{"push":{"pub":{}}}`, strings.Repeat(" ", 100_000) + "1"} {
				_ = ai.newest().Write(context.Background(), websocket.MessageText, []byte(message))
			}
			ai.push(says(call.chatID(), strings.Repeat("panjang ", 10_000), true))
		}
		if result, _ := ai.outcome(t, ai.say(t, chat, "halo")); !strings.HasPrefix(result, `{"kind":"data","data":{"ok":true,"value":{"reply":"panjang panjang`) || len(result) < 80_000 {
			t.Errorf("result = %.200s", result)
		}
	})
}

func TestLostSockets(t *testing.T) {
	for name, test := range map[string]struct {
		change func(ai *fakeAI)
		took   time.Duration
	}{
		"closed": {func(ai *fakeAI) {
			ai.replies = func(call) { go ai.newest().Close(websocket.StatusInternalError, "test") }
		}, 0},
		"cut":         {func(ai *fakeAI) { ai.replies = func(call) { _ = ai.newest().CloseNow() } }, 0},
		"half open":   {func(ai *fakeAI) { ai.silent = true }, time.Minute},
		"cut at once": {func(ai *fakeAI) { ai.accepts = func(call) any { return ai.newest().CloseNow() } }, 0},
		"unconfirmed": {func(ai *fakeAI) { ai.accepts = func(call) any { return nil } }, 15 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			withAI(t, func(t *testing.T, ai *fakeAI) {
				test.change(ai)
				if result, took := ai.outcome(t, ai.say(t, chat, "halo")); result != failed("unavailable") || took != test.took {
					t.Errorf("%s after %s", result, took)
				}
				ai.accepts, ai.replies = nil, func(call call) { ai.push(says(call.chatID(), "kembali", true)) }
				if result, _ := ai.outcome(t, ai.say(t, chat, "lagi")); result != done(`{"reply":"kembali"}`) || len(ai.sockets) != 2 {
					t.Errorf("then %s on socket %d", result, len(ai.sockets))
				}
				if want := []string{"GET neo.character.ai/user/", "GET neo.character.ai/connection/websocket", "GET neo.character.ai/connection/websocket"}; !slices.Equal(ai.requests, want) {
					t.Errorf("asked %q", ai.requests)
				}
			})
		})
	}
}

func TestSilentSocketIsReplaced(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.silent, ai.replies = true, func(call call) { ai.push(says(call.chatID(), "ok", true)) }
		ai.outcome(t, ai.say(t, chat, "halo"))
		time.Sleep(2 * time.Minute)
		if result, took := ai.outcome(t, ai.say(t, chat, "lagi")); result != done(`{"reply":"ok"}`) || took != 0 || len(ai.sockets) != 2 {
			t.Errorf("%s after %s on socket %d", result, took, len(ai.sockets))
		}
	})
}

// A failed connection is shared too: nobody waits for a second one.
func TestChatsFailTogether(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.greets = func(int) any { return nil }
		first, second := ai.say(t, chat, "halo a"), ai.say(t, chat, "halo b")
		for _, id := range []string{first, second} {
			if result, _ := ai.outcome(t, id); result != failed("timeout") {
				t.Errorf("result = %s", result)
			}
		}
		if len(ai.sockets) != 1 {
			t.Errorf("%d sockets", len(ai.sockets))
		}
		ai.greets, ai.replies = nil, func(call call) { ai.push(says(call.chatID(), "ok", true)) }
		if result, _ := ai.outcome(t, ai.say(t, chat, "lagi")); result != done(`{"reply":"ok"}`) {
			t.Errorf("then %s", result)
		}
	})
}

func TestCancelledJobs(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		ai.answers["/connection/websocket"] = hang
		ai.say(t, chat, "halo")
		synctest.Wait()
		started := time.Now()
		ai.queue.Close()
		if took := time.Since(started); took != 0 {
			t.Errorf("a job took %s to end", took)
		}
	})
}

func TestClose(t *testing.T) {
	withAI(t, func(t *testing.T, ai *fakeAI) {
		waiting := ai.say(t, chat, "halo")
		synctest.Wait()
		ai.service.Close()
		if result, took := ai.outcome(t, waiting); result != failed("unavailable") || took != 0 {
			t.Errorf("a waiting chat got %s after %s", result, took)
		}
		if result, took := ai.outcome(t, ai.say(t, chat, "lagi")); result != failed("unavailable") || took != 0 || len(ai.sockets) != 1 {
			t.Errorf("a later chat got %s after %s on socket %d", result, took, len(ai.sockets))
		}
	})
}
