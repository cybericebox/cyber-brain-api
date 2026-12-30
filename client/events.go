package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cybericebox/cyber-brain-api/chat"
)

// Events reads the chat from after the sequence number (0: from the start) and goes on live:
//
//	for event, err := range chatHandle.Events(ctx, after) {
//		if err != nil { ... } // the last step of the loop
//	}
//
// A lost stream is reopened after the last event delivered, so none is missed or repeated. The loop ends without an
// error after the status "closed" or when ctx ends, and with an error when the chat cannot be read: asleep
// (chat.ErrAsleep, or chat.ErrUnreachable when nothing answers), gone, refused, or unreachable for Retry.Attempts tries
// in a row. After Wake it waits for the chat up to Config.WakeTimeout.
func (ch *Chat) Events(ctx context.Context, after uint64) iter.Seq2[chat.Event, error] {
	return func(yield func(chat.Event, error) bool) {
		failures := 0
		for ctx.Err() == nil {
			stop, alive, err := ch.stream(ctx, &after, yield)
			if stop || ctx.Err() != nil {
				return
			}
			// A stream that brought a new event or a heartbeat worked: its end is the first failure of a new row.
			if alive {
				failures = 0
			}
			failures++
			// A chat woken lately is waited for by time; otherwise by the number of tries in a row.
			waiting := ch.waking()
			passing := errors.Is(err, chat.ErrUnreachable) || errors.Is(err, chat.ErrUnavailable) || errors.Is(err, chat.ErrRateLimited) ||
				errors.Is(err, errStreamBroken) || (waiting && errors.Is(err, chat.ErrAsleep))
			final := err != nil && !passing
			if final || (!waiting && failures >= ch.client.cfg.Retry.Attempts) {
				yield(chat.Event{}, err)
				return
			}
			if ch.client.cfg.Retry.pause(ctx, failures-1, 0) != nil {
				return
			}
		}
	}
}

// closedChat says that this is the last event of a chat.
func closedChat(event chat.Event) bool {
	var status chat.Status
	return event.Type == chat.TypeStatus && json.Unmarshal(event.Data, &status) == nil && status.Status == chat.StatusClosed
}

var errStreamBroken = errors.New("client: the event stream broke off")

// stream reads one connection. stop says the loop is over for good.
func (ch *Chat) stream(ctx context.Context, after *uint64, yield func(chat.Event, error) bool) (stop, alive bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A server that stays silent, before the headers or after, is dropped.
	idle := time.AfterFunc(ch.client.cfg.IdleTimeout, cancel)
	defer idle.Stop()
	resp, _, err := ch.try(ctx, call{
		method: http.MethodGet, path: "/events?after=" + strconv.FormatUint(*after, 10), long: true,
		header: http.Header{"Accept": {"text/event-stream"}},
	})
	if err != nil {
		return false, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	ch.answered()
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return false, false, fmt.Errorf("client: the answer is not an event stream: %w", chat.ErrInternal)
	}
	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(make([]byte, 0, 64<<10), chat.MaxEventBytes)
	var id, name string
	var data []string
	for lines.Scan() {
		idle.Reset(ch.client.cfg.IdleTimeout)
		line := lines.Text()
		if line != "" {
			// A line that starts with a colon is a comment: the server's heartbeat.
			alive = alive || strings.HasPrefix(line, ":")
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "id":
				id = value
			case "event":
				name = value
			case "data":
				data = append(data, value)
			}
			continue
		}
		seq, parseErr := strconv.ParseUint(id, 10, 64)
		event := chat.Event{Seq: seq, Type: chat.Type(name), Data: json.RawMessage(strings.Join(data, "\n"))}
		id, name, data = "", "", nil
		if parseErr != nil || seq <= *after || !json.Valid(event.Data) {
			continue
		}
		*after, alive = seq, true
		// The consumer's own time is not the server's silence.
		idle.Stop()
		if !yield(event, nil) {
			return true, alive, nil
		}
		idle.Reset(ch.client.cfg.IdleTimeout)
		if ch.over(event) {
			return true, alive, nil
		}
	}
	if scanErr := lines.Err(); errors.Is(scanErr, bufio.ErrTooLong) {
		return false, alive, fmt.Errorf("client: an event above the limit: %w", chat.ErrTooLarge)
	} else if scanErr != nil && !errors.Is(scanErr, io.EOF) {
		return false, alive, fmt.Errorf("%w: %w", errStreamBroken, scanErr)
	}
	return false, alive, errStreamBroken
}
