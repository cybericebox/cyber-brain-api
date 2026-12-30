package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/cybericebox/cyber-brain-api/chat"
	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
	"github.com/cybericebox/cyber-brain-api/run"
)

// RunUpTimeout is how long the calls of a Run wait for a run that has not come up yet. The context ends the wait earlier.
const RunUpTimeout = 10 * time.Minute

// RunRef is what a client stores about a run.
type RunRef struct {
	ID, Subject, Address string
	// EndsAt is when the run is removed at the latest.
	EndsAt time.Time
}

// Run is one run. It is safe for concurrent use. A run that never comes up, and one that is over, does not answer:
// chat.ErrAsleep or chat.ErrUnreachable.
type Run struct {
	// inner makes the calls: a run is spoken to as a chat is, only that nothing wakes it.
	inner  *Chat
	endsAt time.Time
}

// StartRun makes a run of the subject. requestID makes a repeat return the same run; empty takes a random one, good for the
// retries of this call only. A server that makes no runs answers codes.Unimplemented; LimitOf tells a refusal by a limit.
func (c *Client) StartRun(ctx context.Context, subject, requestID string) (*Run, error) {
	if requestID == "" {
		requestID = rand.Text()
	}
	resp, err := unary(ctx, c, 0, func(ctx context.Context) (*brainv2.StartRunResponse, error) {
		return c.runs.StartRun(ctx, &brainv2.StartRunRequest{Subject: subject, RequestId: requestID})
	})
	if err != nil {
		return nil, err
	}
	in := resp.GetRun()
	return c.Run(RunRef{ID: in.GetRunId(), Subject: subject, Address: in.GetAddress(), EndsAt: in.GetEndsAt().AsTime()})
}

// Run is the handle of a stored run. It calls nothing.
func (c *Client) Run(ref RunRef) (*Run, error) {
	inner, err := c.Chat(ChatRef{ID: ref.ID, Subject: ref.Subject, Address: ref.Address})
	if err != nil {
		return nil, err
	}
	inner.base, inner.wakes = run.BasePath, false
	inner.over = func(event chat.Event) bool { return run.Type(event.Type) == run.TypeResult }
	inner.wakingUntil = time.Now().Add(RunUpTimeout)
	return &Run{inner: inner, endsAt: ref.EndsAt}, nil
}

// EndRun removes a run and says what it used; one that is already gone is a success without numbers.
func (c *Client) EndRun(ctx context.Context, subject, runID string) (*brainv2.EndRunResponse, error) {
	resp, err := unary(ctx, c, 0, func(ctx context.Context) (*brainv2.EndRunResponse, error) {
		return c.runs.EndRun(ctx, &brainv2.EndRunRequest{Subject: subject, RunId: runID})
	})
	if errors.Is(err, chat.ErrNotFound) {
		return &brainv2.EndRunResponse{}, nil
	}
	return resp, err
}

// Ref is what to store about the run.
func (r *Run) Ref() RunRef {
	ref := r.inner.Ref()
	return RunRef{ID: ref.ID, Subject: ref.Subject, Address: ref.Address, EndsAt: r.endsAt}
}

// PutFile gives the run a file of the task, before Start. name is a path with slashes inside the folder of the task; the same
// name again replaces the file. open is called for every try.
func (r *Run) PutFile(ctx context.Context, name string, size int64, open func() (io.ReadCloser, error)) error {
	if name == "" || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") || name == "." {
		return fmt.Errorf("client: %q is no name of a file: %w", name, chat.ErrBadRequest)
	}
	parts := strings.Split(name, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	in := call{
		method: http.MethodPut, path: "/files/" + strings.Join(parts, "/"), length: size, long: true,
		header: http.Header{"Content-Type": {"application/octet-stream"}},
	}
	if size > 0 { // an empty body has no length to announce otherwise
		in.body = open
	}
	return r.inner.done(ctx, in)
}

// JoinNetwork connects the run to the machines of the task, before Start: with the text of a WireGuard configuration made for
// this run, as a participant gets one. It returns when the network has answered. The same configuration again is a success,
// another one replaces it. chat.ErrNoNetwork: it does not answer; chat.ErrBadRequest: it is not taken, for example because it
// covers more than private IPv4 networks.
func (r *Run) JoinNetwork(ctx context.Context, wireguard string) error {
	body, err := json.Marshal(run.NetworkRequest{WireGuard: wireguard})
	if err != nil {
		return err
	}
	return r.inner.done(ctx, call{
		method: http.MethodPut, path: "/network", length: int64(len(body)), long: true,
		header: http.Header{"Content-Type": {"application/json"}},
		body:   func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil },
	})
}

// Start begins the work on a task with this text. A repeat of a call whose answer was lost is a success.
func (r *Run) Start(ctx context.Context, text string) error {
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("client: a task without a text: %w", chat.ErrBadRequest)
	}
	if len(text) > run.MaxTextBytes {
		return fmt.Errorf("client: a text of %d bytes: %w", len(text), chat.ErrTooLarge)
	}
	err := r.inner.post(ctx, "/start", run.StartRequest{Text: text})
	var answer *chat.Error
	if errors.As(err, &answer) && answer.Code == run.CodeStarted {
		return nil
	}
	return err
}

// Events reads the run from after the sequence number (0: from the start) and goes on live, up to the result. A lost stream is
// reopened after the last event delivered. The loop ends without an error after the result or when ctx ends.
func (r *Run) Events(ctx context.Context, after uint64) iter.Seq2[run.Event, error] {
	return func(yield func(run.Event, error) bool) {
		for event, err := range r.inner.Events(ctx, after) {
			if !yield(run.Event{Seq: event.Seq, Type: run.Type(event.Type), Data: event.Data}, err) {
				return
			}
		}
	}
}

// Judge says what an answer is worth. It may be repeated; another judgement of the same answer is chat.ErrConflict.
func (r *Run) Judge(ctx context.Context, answer int, judgement run.Judgement) error {
	return r.inner.post(ctx, "/answers/"+strconv.Itoa(answer), run.JudgeRequest{Judgement: judgement})
}

// Stop ends the work early. The result still comes through Events.
func (r *Run) Stop(ctx context.Context) error { return r.inner.post(ctx, "/stop", nil) }

// End removes the run at the controller and says what it used.
func (r *Run) End(ctx context.Context) (*brainv2.EndRunResponse, error) {
	return r.inner.client.EndRun(ctx, r.inner.subject, r.inner.id)
}
