package cai

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	socketURL    = "wss://neo.character.ai/connection/websocket"
	replyTimeout = 90 * time.Second
)

var errSilence = fail(timeout, "no reply in time")

// realtime is the part of Character.AI that talks. One socket serves all
// chats; it is opened when it is needed and replaced when it breaks.
type realtime struct {
	rest    *rest
	owner   account         // Known after the first connection.
	running context.Context // Ends with stop.
	stop    context.CancelCauseFunc

	lock   sync.Mutex
	latest *attempt
}

// attempt is a link, or the wait for one.
type attempt struct {
	done chan struct{}
	link *link
	err  error
}

func newRealtime(rest *rest) *realtime {
	running, stop := context.WithCancelCause(context.Background())
	return &realtime{rest: rest, running: running, stop: stop}
}

func (r *realtime) createChat(ctx context.Context, characterID string) (chatID, greeting string, err error) {
	chatID = newID()
	talk, err := r.begin(ctx, chatID)
	if err != nil {
		return "", "", err
	}
	talk.send("create_chat", map[string]any{
		"chat_type": "TYPE_ONE_ON_ONE",
		"chat": map[string]any{
			"chat_id": chatID, "creator_id": r.owner.id, "visibility": "VISIBILITY_PRIVATE",
			"character_id": characterID, "type": "TYPE_ONE_ON_ONE",
		},
		"with_greeting": true,
	})
	greeting, created, err := talk.listen()
	talk.end()
	if err == errSilence && created {
		err = nil // The chat works without a greeting.
	}
	return talk.chatID, greeting, err
}

func (r *realtime) sendMessage(ctx context.Context, chatID, characterID, text string) (string, error) {
	talk, err := r.begin(ctx, chatID)
	if err != nil {
		return "", err
	}
	defer talk.end()
	candidateID := newID()
	talk.send("create_and_generate_turn", map[string]any{
		"chat_type": "TYPE_ONE_ON_ONE", "num_candidates": 1, "tts_enabled": false, "selected_language": "",
		"character_id": characterID, "user_name": r.owner.name,
		"turn": map[string]any{
			"turn_key":             map[string]any{"turn_id": newID(), "chat_id": chatID},
			"author":               map[string]any{"author_id": r.owner.id, "is_human": true, "name": r.owner.name},
			"candidates":           []any{map[string]any{"candidate_id": candidateID, "raw_content": text}},
			"primary_candidate_id": candidateID,
		},
	})
	reply, _, err := talk.listen()
	if err == errSilence && reply != "" {
		return reply, nil // A part is better than nothing.
	}
	if err == nil && reply == "" {
		err = fail(unavailable, "empty final reply")
	}
	return reply, err
}

// newID is a random UUID.
func newID() string {
	var id [16]byte
	_, _ = rand.Read(id[:]) // Never fails; it would crash the program.
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

// connect returns the link. Everyone who needs it while it is being opened
// shares the attempt, and also its failure.
func (r *realtime) connect(ctx context.Context) (*link, error) {
	r.lock.Lock()
	try := r.latest
	if try == nil || try.isOver() {
		try = &attempt{done: make(chan struct{})}
		r.latest = try
		go func() {
			defer close(try.done)
			try.link, try.err = r.open()
		}()
	}
	r.lock.Unlock()
	select {
	case <-try.done:
		return try.link, try.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (a *attempt) isOver() bool {
	select {
	case <-a.done:
		return a.err != nil || a.link.alive.Err() != nil
	default:
		return false
	}
}

// open connects to the events of the account.
func (r *realtime) open() (*link, error) {
	if r.owner.id == "" {
		owner, err := r.rest.account(r.running)
		if err != nil {
			return nil, err
		}
		r.owner = owner
	}
	ctx, cancel := context.WithTimeout(r.running, requestTimeout)
	defer cancel()
	socket, response, err := websocket.Dial(ctx, socketURL, &websocket.DialOptions{
		HTTPClient: r.rest.client.HTTP,
		HTTPHeader: http.Header{
			"User-Agent": {userAgent}, "Origin": {website}, "Accept-Language": {"en-US,en;q=0.9"},
			// Only this cookie holds the token; it must never appear in a frame.
			"Cookie": {`HTTP_AUTHORIZATION="Token ` + r.rest.token + `"`},
		},
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		if response != nil && (response.StatusCode == 401 || response.StatusCode == 403) {
			return nil, fail(accountTrouble, "handshake %d", response.StatusCode)
		}
		return nil, fail(unavailable, "%v", err)
	}
	link := newLink(r.running, socket)
	for _, frame := range []map[string]any{{"connect": struct{}{}}, {"subscribe": map[string]any{"channel": "user#" + r.owner.id}}} {
		if err := link.ask(frame); err != nil {
			link.drop(err)
			return nil, err
		}
	}
	return link, nil
}

// begin joins the link for one command.
func (r *realtime) begin(ctx context.Context, chatID string) (*conversation, error) {
	link, err := r.connect(ctx)
	if err != nil {
		return nil, err
	}
	talk := &conversation{link: link, requestID: newID(), chatID: chatID, events: make(chan any), refused: make(chan error, 1)}
	talk.ctx, talk.cancel = context.WithTimeoutCause(ctx, replyTimeout, errSilence)
	link.join(talk)
	return talk, nil
}

// conversation is one command and the events it leads to.
type conversation struct {
	link      *link
	requestID string
	chatID    string // Belongs to the link until the end.
	events    chan any
	refused   chan error
	ctx       context.Context
	cancel    context.CancelFunc
}

func (c *conversation) end() {
	c.cancel()
	c.link.leave(c)
}

func (c *conversation) send(command string, payload map[string]any) {
	go func() {
		if err := c.link.ask(map[string]any{"rpc": map[string]any{
			"method": "unused_command", "data": map[string]any{"command": command, "request_id": c.requestID, "payload": payload},
		}}); err != nil {
			c.refused <- err
		}
	}()
}

// listen waits until the character has finished. With an error it returns what
// the character has said so far, and whether a new chat has been created.
func (c *conversation) listen() (said string, created bool, err error) {
	for {
		event, err := c.next()
		if err != nil {
			return said, created, err
		}
		created = created || at(event, "command") == chatCreated
		if words, final, ok := spoken(event); ok {
			if said = strings.TrimSpace(words); final {
				return said, created, nil
			}
		}
	}
}

func (c *conversation) next() (event any, err error) {
	lost := c.link.alive
	select {
	case event := <-c.events:
		return event, refusal(event)
	case err := <-c.refused:
		if lost.Err() != nil { // Says more than the command that was lost with it.
			err = context.Cause(lost)
		}
		return nil, err
	case <-lost.Done():
		return nil, context.Cause(lost)
	case <-c.ctx.Done():
		return nil, context.Cause(c.ctx)
	}
}
