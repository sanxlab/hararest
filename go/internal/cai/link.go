package cai

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/sanxlab/hararest/go/internal/web"
)

// The server pings every 25 s. A socket that is silent for longer is dead,
// even when TCP has not noticed.
const idleTimeout = time.Minute

// link is an open socket that speaks the JSON protocol of Centrifuge. All
// events of the account arrive on it, whatever chat they belong to.
type link struct {
	socket *websocket.Conn
	alive  context.Context // Its cause tells why the link ended.
	drop   context.CancelCauseFunc

	lock          sync.Mutex
	asked         int
	answers       map[int]chan any // Of the frames that wait for one.
	conversations map[*conversation]bool
}

func newLink(running context.Context, socket *websocket.Conn) *link {
	socket.SetReadLimit(maxBytes)
	link := &link{socket: socket, answers: map[int]chan any{}, conversations: map[*conversation]bool{}}
	link.alive, link.drop = context.WithCancelCause(running)
	go link.read()
	return link
}

func (l *link) join(talk *conversation) {
	l.lock.Lock()
	defer l.lock.Unlock()
	l.conversations[talk] = true
}

func (l *link) leave(talk *conversation) {
	l.lock.Lock()
	defer l.lock.Unlock()
	delete(l.conversations, talk)
}

// ask sends a frame and waits until the server confirms it.
func (l *link) ask(frame map[string]any) error {
	answer := make(chan any, 1)
	l.lock.Lock()
	l.asked++
	number := l.asked
	l.answers[number] = answer
	l.lock.Unlock()
	defer l.answered(number)

	frame["id"] = number
	if err := l.write(frame); err != nil {
		return err
	}
	select {
	case reply := <-answer:
		if problem := at(reply, "error"); problem != nil {
			return rejection(problem)
		}
		return nil
	case <-l.alive.Done():
		return context.Cause(l.alive)
	case <-time.After(requestTimeout):
		// Keeping this link would make every later request time out as well.
		l.drop(fail(unavailable, "no response to frame %d", number))
		return fail(timeout, "no response to frame %d", number)
	}
}

// answered returns who waits for an answer, once.
func (l *link) answered(number int) chan any {
	l.lock.Lock()
	defer l.lock.Unlock()
	answer := l.answers[number]
	delete(l.answers, number)
	return answer
}

func (l *link) write(frame any) error {
	message, _ := web.Encode(frame) // Plain values never fail.
	ctx, cancel := context.WithTimeout(l.alive, requestTimeout)
	defer cancel()
	if err := l.socket.Write(ctx, websocket.MessageText, message); err != nil {
		l.drop(fail(unavailable, "socket lost: %v", err))
	}
	return context.Cause(l.alive)
}

// read hands out what arrives until the link ends.
func (l *link) read() {
	defer l.socket.CloseNow()
	for {
		ctx, cancel := context.WithTimeout(l.alive, idleTimeout)
		_, message, err := l.socket.Read(ctx)
		cancel()
		if err != nil {
			l.drop(fail(unavailable, "socket lost: %v", err))
			return
		}
		// A busy server puts several frames into one message.
		for frames := decoder(message); ; {
			var frame any
			if frames.Decode(&frame) != nil {
				break
			}
			l.receive(frame)
		}
	}
}

func (l *link) receive(frame any) {
	members, ok := frame.(map[string]any)
	if !ok {
		return
	}
	if _, ping := members["ping"]; ping || len(members) == 0 {
		// Without an answer the server closes the socket.
		_ = l.write(map[string]any{"pong": struct{}{}})
		return
	}
	if id, ok := members["id"].(json.Number); ok {
		number, _ := id.Int64()
		if answer := l.answered(int(number)); answer != nil {
			answer <- frame
			return
		}
	}
	event := at(frame, "push", "pub", "data")
	for _, talk := range l.concerned(event) {
		select {
		case talk.events <- event:
		case <-talk.ctx.Done():
		}
	}
}

// concerned are the conversations an event belongs to.
func (l *link) concerned(event any) []*conversation {
	requestID := text(at(event, "request_id"))
	chatID := text(first(at(event, "chat", "chat_id"), at(event, "turn", "turn_key", "chat_id"), at(event, "chat_id")))
	l.lock.Lock()
	defer l.lock.Unlock()
	var concerned []*conversation
	for talk := range l.conversations {
		if (requestID == "" || talk.requestID != requestID) && (chatID == "" || talk.chatID != chatID) {
			continue
		}
		if id, ok := at(event, "chat", "chat_id").(string); ok && at(event, "command") == chatCreated {
			talk.chatID = id // The server may choose another one, which later events have.
		}
		concerned = append(concerned, talk)
	}
	return concerned
}
