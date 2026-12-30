package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/cybericebox/cyber-brain-api/chat"
	"github.com/cybericebox/cyber-brain-api/run"
)

// Chat is one chat. It is safe for concurrent use.
//
// A call that changes something, and Archive, wakes a chat that does not answer, once, and then repeats itself for up
// to Config.WakeTimeout while the chat starts. Events does not wake: reading is not a reason to, so call Wake when the
// person opens the chat.
type Chat struct {
	client      *Client
	id, subject string

	mu        sync.Mutex
	address   string
	removeAt  time.Time
	onAddress func(ChatRef)
	// wakingUntil: a chat woken lately may not answer yet.
	wakingUntil time.Time

	// base is where the server keeps it, over says which event is the last, and a run (never woken) differs in both.
	base  string
	over  func(chat.Event) bool
	wakes bool
}

func (ch *Chat) waking() bool {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return time.Now().Before(ch.wakingUntil)
}

func (ch *Chat) answered() {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	ch.wakingUntil = time.Time{}
}

// Chat is the handle of a stored chat. It calls nothing.
func (c *Client) Chat(ref ChatRef) (*Chat, error) {
	if !chat.ValidID(ref.ID) {
		return nil, fmt.Errorf("client: %q is not a chat id: %w", ref.ID, chat.ErrNotFound)
	}
	if err := validAddress(ref.Address); err != nil {
		return nil, err
	}
	return &Chat{
		client: c, id: ref.ID, subject: ref.Subject, address: ref.Address, removeAt: ref.RemoveAt,
		base: chat.BasePath, over: closedChat, wakes: true,
	}, nil
}

// Ref is what to store about the chat.
func (ch *Chat) Ref() ChatRef {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ChatRef{ID: ch.id, Subject: ch.subject, Address: ch.address, RemoveAt: ch.removeAt}
}

// OnAddress is called with the new reference when a wake moved the chat, so it can be stored.
func (ch *Chat) OnAddress(f func(ChatRef)) {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	ch.onAddress = f
}

// Wake brings the chat back and takes the address of the answer. The chat may still be starting when it returns: the
// calls that follow wait for it up to Config.WakeTimeout. chat.ErrNotFound means there is no chat.
func (ch *Chat) Wake(ctx context.Context) error {
	ref, err := ch.client.WakeChat(ctx, ch.subject, ch.id)
	if err != nil {
		return err
	}
	ch.mu.Lock()
	moved, notify := ref.Address != ch.address, ch.onAddress
	ch.address, ch.removeAt = ref.Address, ref.RemoveAt
	ch.wakingUntil = time.Now().Add(ch.client.cfg.WakeTimeout)
	ch.mu.Unlock()
	if moved && notify != nil {
		notify(ref)
	}
	return nil
}

// Close ends the chat at the controller.
func (ch *Chat) Close(ctx context.Context) error {
	return ch.client.CloseChat(ctx, ch.subject, ch.id)
}

// call describes one HTTP request that can be made again.
type call struct {
	method, path string
	header       http.Header
	// body opens the request body anew for every try; nil without one.
	body   func() (io.ReadCloser, error)
	length int64
	// long: the try is bounded by the caller's context only.
	long bool
}

// do makes the call until it succeeds, cannot be repeated, or the tries or the wait for a starting chat are over. The
// response of a success is returned with its body open. Every call is safe to repeat.
func (ch *Chat) do(ctx context.Context, in call) (*http.Response, error) {
	resp, _, err := ch.doTracked(ctx, in)
	return resp, err
}

// doTracked is do that also says whether an earlier try may have reached the server although it failed.
func (ch *Chat) doTracked(ctx context.Context, in call) (resp *http.Response, unsure bool, err error) {
	woken := false
	var last error
	for attempt := 0; ; attempt++ {
		resp, sent, err := ch.try(ctx, in)
		if err == nil {
			ch.answered()
			return resp, unsure, nil
		}
		if errors.Is(err, errBody) {
			// A body that cannot be read again: what made us try again is the news.
			return nil, unsure, errors.Join(last, err)
		}
		if ctx.Err() != nil {
			return nil, unsure, errors.Join(ctx.Err(), err)
		}
		last = err
		notAnswering := errors.Is(err, chat.ErrAsleep) || (!sent && errors.Is(err, chat.ErrUnreachable))
		waiting := ch.waking()
		if notAnswering && !waiting && !woken && ch.wakes {
			woken = true
			if wakeErr := ch.Wake(ctx); wakeErr != nil {
				if errors.Is(wakeErr, chat.ErrNotFound) {
					return nil, unsure, wakeErr
				}
				return nil, unsure, errors.Join(wakeErr, err)
			}
			attempt = -1
			continue
		}
		unreachable := errors.Is(err, chat.ErrUnreachable) || errors.Is(err, chat.ErrUnavailable)
		unsure = unsure || (sent && unreachable)
		again := unreachable || errors.Is(err, chat.ErrRateLimited) || (waiting && notAnswering)
		if !again || (!waiting && attempt+1 >= ch.client.cfg.Retry.Attempts) {
			return nil, unsure, err
		}
		atLeast := ch.client.cfg.Retry.MinDelay
		var answer *chat.Error
		if errors.As(err, &answer) {
			atLeast = max(atLeast, answer.RetryAfter)
		}
		if waitErr := ch.client.cfg.Retry.pause(ctx, attempt, atLeast); waitErr != nil {
			return nil, unsure, errors.Join(waitErr, err)
		}
	}
}

var errBody = errors.New("client: the request body cannot be read")

// try makes the call once. sent is false when no connection was made, so the server saw nothing.
func (ch *Chat) try(ctx context.Context, in call) (resp *http.Response, sent bool, err error) {
	cancel := context.CancelFunc(func() {})
	if !in.long {
		ctx, cancel = context.WithTimeout(ctx, ch.client.cfg.CallTimeout)
	}
	ref := ch.Ref()
	url := "https://" + ref.Address + ch.base + ref.ID + in.path
	var body io.ReadCloser
	if in.body != nil {
		if body, err = in.body(); err != nil {
			cancel()
			return nil, true, fmt.Errorf("%w: %w", errBody, err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, in.method, url, body)
	if err != nil {
		cancel()
		return nil, true, err
	}
	req.ContentLength = in.length
	for k, v := range in.header {
		req.Header[k] = v
	}
	req.Header.Set(chat.HeaderSubject, ref.Subject)
	resp, err = ch.client.http.Do(req)
	if err != nil {
		cancel()
		var op *net.OpError
		dialed := !errors.As(err, &op) || op.Op != "dial"
		return nil, dialed, fmt.Errorf("%w: %w", chat.ErrUnreachable, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer cancel()
		failure := chat.ReadError(resp)
		_ = resp.Body.Close()
		return nil, true, failure
	}
	resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, true, nil
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

// done makes a call whose success has nothing to read.
func (ch *Chat) done(ctx context.Context, in call) error {
	resp, err := ch.do(ctx, in)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.Body.Close()
}

func (ch *Chat) post(ctx context.Context, path string, payload any) error {
	in := call{method: http.MethodPost, path: path}
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		in.header = http.Header{"Content-Type": {"application/json"}}
		in.body = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(raw)), nil }
		in.length = int64(len(raw))
	}
	return ch.done(ctx, in)
}

// Source is a module archive to give a chat. The archive is opaque here; Format names its format and version.
type Source struct {
	Format string
	Size   int64
	SHA256 [sha256.Size]byte
	// Open reads the archive from its start; it is called for every try.
	Open func() (io.ReadCloser, error)
}

// BytesSource is the source of an archive held in memory.
func BytesSource(format string, archive []byte) Source {
	return Source{
		Format: format, Size: int64(len(archive)), SHA256: sha256.Sum256(archive),
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(archive)), nil },
	}
}

// FileSource is the source of an archive file. It reads the file once to hash it.
func FileSource(format, path string) (Source, error) {
	f, err := os.Open(path)
	if err != nil {
		return Source{}, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return Source{}, err
	}
	out := Source{Format: format, Size: size, Open: func() (io.ReadCloser, error) { return os.Open(path) }}
	copy(out.SHA256[:], h.Sum(nil))
	return out, nil
}

// PutSource gives the chat the module it edits.
func (ch *Chat) PutSource(ctx context.Context, src Source) error {
	if src.Size <= 0 || src.Size > chat.MaxSourceBytes {
		return fmt.Errorf("client: an archive of %d bytes: %w", src.Size, chat.ErrTooLarge)
	}
	return ch.done(ctx, call{
		method: http.MethodPut, path: "/source", body: src.Open, length: src.Size, long: true,
		header: http.Header{
			"Content-Type": {"application/zip"}, chat.HeaderArchiveFormat: {src.Format},
			chat.HeaderContentDigest: {chat.FormatDigest(src.SHA256)},
		},
	})
}

// PutFigures tells the chat how the module it edits has done so far: one JSON object, before PutSource.
func (ch *Chat) PutFigures(ctx context.Context, figures json.RawMessage) error {
	if len(figures) > chat.MaxFiguresBytes {
		return fmt.Errorf("client: figures of %d bytes: %w", len(figures), chat.ErrTooLarge)
	}
	if trimmed := bytes.TrimSpace(figures); len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return fmt.Errorf("client: the figures are not a JSON object: %w", chat.ErrBadRequest)
	}
	return ch.done(ctx, call{
		method: http.MethodPut, path: "/figures", header: http.Header{"Content-Type": {"application/json"}},
		body: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(figures)), nil }, length: int64(len(figures)),
	})
}

// Send delivers a message of the author. messageID makes a repeat harmless; empty takes a random one, good for the
// retries of this call only.
func (ch *Chat) Send(ctx context.Context, text, messageID string) error {
	if text == "" {
		return fmt.Errorf("client: an empty message: %w", chat.ErrBadRequest)
	}
	if len(text) > chat.MaxMessageBytes {
		return fmt.Errorf("client: a message of %d bytes: %w", len(text), chat.ErrTooLarge)
	}
	if messageID == "" {
		messageID = rand.Text()
	}
	return ch.post(ctx, "/messages", chat.MessageRequest{Text: text, MessageID: messageID})
}

// Start starts the work on the described module. Without an agreed module it is chat.ErrNotReady, while the chat is
// replying or building chat.ErrBusy.
func (ch *Chat) Start(ctx context.Context) error {
	resp, unsure, err := ch.doTracked(ctx, call{method: http.MethodPost, path: "/start"})
	if err != nil {
		// An earlier try whose answer was lost has started the work.
		if unsure && errors.Is(err, chat.ErrBusy) {
			return nil
		}
		return err
	}
	return resp.Body.Close()
}

// Stop asks the running work to end.
func (ch *Chat) Stop(ctx context.Context) error { return ch.post(ctx, "/stop", nil) }

// Saved tells the chat the finished module is saved.
func (ch *Chat) Saved(ctx context.Context, exerciseID string) error {
	return ch.post(ctx, "/save", chat.SaveRequest{ExerciseID: exerciseID})
}

// SaveFailed tells the chat the finished module could not be saved.
func (ch *Chat) SaveFailed(ctx context.Context, failure chat.SaveFailure) error {
	if failure.Code == "" {
		return fmt.Errorf("client: a save failure without a code: %w", chat.ErrBadRequest)
	}
	return ch.post(ctx, "/save_failed", failure)
}

// Checked tells the chat how a check of its module went: what the runs of its tasks came to. The chat answers with a message, and
// may agree on a corrected module, which Start builds. checkID makes a repeat harmless. chat.ErrNotReady: no module is built
// yet; chat.ErrBusy: the chat is replying or building, try again after it.
func (ch *Chat) Checked(ctx context.Context, checkID string, reports []run.Report) error {
	if checkID == "" || len(reports) == 0 || len(reports) > run.MaxReports {
		return fmt.Errorf("client: a check needs an id and 1 to %d reports: %w", run.MaxReports, chat.ErrBadRequest)
	}
	return ch.post(ctx, "/checks", run.CheckRequest{CheckID: checkID, Reports: reports})
}

// PutAttachment uploads one file under an id of the caller and returns the id; empty takes a random one, good for the
// retries of this call only. open is called for every try: a source that can be read once cannot be retried.
func (ch *Chat) PutAttachment(ctx context.Context, id, name string, open func() (io.ReadCloser, error)) (string, error) {
	if id == "" {
		id = rand.Text()
	}
	if !chat.ValidID(id) {
		return "", fmt.Errorf("client: %q is not an attachment id: %w", id, chat.ErrBadRequest)
	}
	boundary := multipart.NewWriter(io.Discard).Boundary()
	body := func() (io.ReadCloser, error) {
		file, err := open()
		if err != nil {
			return nil, err
		}
		r, w := io.Pipe()
		go func() {
			defer func() { _ = file.Close() }()
			form := multipart.NewWriter(w)
			err := form.SetBoundary(boundary)
			var part io.Writer
			if err == nil {
				part, err = form.CreateFormFile("file", name)
			}
			if err == nil {
				_, err = io.Copy(part, file)
			}
			if err == nil {
				err = form.Close()
			}
			_ = w.CloseWithError(err)
		}()
		return r, nil
	}
	return id, ch.done(ctx, call{
		method: http.MethodPut, path: "/attachments/" + id, body: body, length: -1, long: true,
		header: http.Header{"Content-Type": {"multipart/form-data; boundary=" + boundary}},
	})
}

// RemoveAttachment drops one attachment.
func (ch *Chat) RemoveAttachment(ctx context.Context, id string) error {
	if !chat.ValidID(id) {
		return fmt.Errorf("client: %q is not an attachment id: %w", id, chat.ErrNotFound)
	}
	return ch.done(ctx, call{method: http.MethodDelete, path: "/attachments/" + id})
}
