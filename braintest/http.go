package braintest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/cybericebox/cyber-brain-api/chat"
	"github.com/cybericebox/cyber-brain-api/run"
)

func discardLog() *log.Logger { return log.New(io.Discard, "", 0) }

func fail(w http.ResponseWriter, status int, code chat.Code) {
	chat.WriteError(w, chat.Error{Status: status, Code: code, Message: string(code)})
}

// handler is the chat API of one chat.
func (b *Brain) handler(id string) http.Handler {
	mux := http.NewServeMux()
	route := func(pattern string, serve func(http.ResponseWriter, *http.Request, *fakeChat)) {
		method, path := pattern[:bytes.IndexByte([]byte(pattern), ' ')], pattern[bytes.IndexByte([]byte(pattern), ' ')+1:]
		mux.HandleFunc(method+" "+chat.BasePath+"{chat}"+path, func(w http.ResponseWriter, r *http.Request) {
			b.mu.Lock()
			var scripted *chat.Error
			if len(b.failHTTP) > 0 {
				scripted, b.failHTTP = &b.failHTTP[0], b.failHTTP[1:]
			}
			c, ok := b.chats[r.PathValue("chat")]
			ok = ok && c.ID == id && c.Subject == r.Header.Get(chat.HeaderSubject)
			closed, asleep := ok && c.Closed, ok && (c.Asleep || time.Now().Before(c.wakingUntil))
			b.mu.Unlock()
			switch {
			case scripted != nil:
				chat.WriteError(w, *scripted)
			case !ok:
				fail(w, http.StatusNotFound, chat.CodeNotFound)
			case closed:
				fail(w, http.StatusGone, chat.CodeGone)
			case asleep:
				fail(w, http.StatusConflict, chat.CodeAsleep)
			default:
				serve(w, r, c)
			}
		})
	}
	route("PUT /figures", b.putFigures)
	route("PUT /source", b.putSource)
	route("POST /messages", b.postMessage)
	route("POST /start", b.start)
	route("POST /stop", b.stop)
	route("GET /events", b.events)
	route("PUT /attachments/{id}", b.putAttachment)
	route("DELETE /attachments/{id}", b.removeAttachment)
	route("GET /archive", b.getArchive)
	route("POST /save", b.save)
	route("POST /save_failed", b.saveFailed)
	route("POST /checks", b.checked)
	return mux
}

// busy says the chat is building; a test makes it so by emitting the status "working".
func busy(w http.ResponseWriter, c *fakeChat) bool {
	if c.Status != chat.StatusWorking {
		return false
	}
	fail(w, http.StatusConflict, chat.CodeBusy)
	return true
}

// start takes a module agreed on: the status "ready", or one of those after a build.
func (b *Brain) start(w http.ResponseWriter, _ *http.Request, c *fakeChat) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if busy(w, c) {
		return
	}
	switch c.Status {
	case chat.StatusReady, chat.StatusDone, chat.StatusFailed, chat.StatusStopped:
	default:
		fail(w, http.StatusConflict, chat.CodeNotReady)
		return
	}
	c.Starts++
	_, _ = c.emit(chat.TypeStatus, chat.Status{Status: chat.StatusWorking})
	w.WriteHeader(http.StatusAccepted)
}

func (b *Brain) stop(w http.ResponseWriter, _ *http.Request, c *fakeChat) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c.Stops++
	if c.Status == chat.StatusWorking {
		_, _ = c.emit(chat.TypeStatus, chat.Status{Status: chat.StatusStopped})
	}
	w.WriteHeader(http.StatusAccepted)
}

func (b *Brain) putSource(w http.ResponseWriter, r *http.Request, c *fakeChat) {
	want, err := chat.ParseDigest(r.Header.Get(chat.HeaderContentDigest))
	format := r.Header.Get(chat.HeaderArchiveFormat)
	if err != nil || format == "" || r.ContentLength <= 0 {
		fail(w, http.StatusBadRequest, chat.CodeBadRequest)
		return
	}
	data, failure := readAll(r.Body, chat.MaxSourceBytes)
	if failure != nil {
		chat.WriteError(w, *failure)
		return
	}
	if sha256.Sum256(data) != want {
		fail(w, http.StatusUnprocessableEntity, chat.CodeDigestMismatch)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case c.Source == nil && c.WithSource:
		c.Source, c.SourceFormat = data, format
		_, _ = c.emit(chat.TypeStatus, chat.Status{Status: chat.StatusTalking})
	case !bytes.Equal(c.Source, data):
		fail(w, http.StatusConflict, chat.CodeConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (b *Brain) putFigures(w http.ResponseWriter, r *http.Request, c *fakeChat) {
	data, failure := readAll(r.Body, chat.MaxFiguresBytes)
	if failure != nil {
		chat.WriteError(w, *failure)
		return
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil || object == nil {
		fail(w, http.StatusBadRequest, chat.CodeBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	repeated := c.Figures != nil && bytes.Equal(c.Figures, data)
	if !repeated && (!c.WithSource || c.Source != nil || c.Figures != nil) {
		fail(w, http.StatusConflict, chat.CodeConflict)
		return
	}
	c.Figures = data
	w.WriteHeader(http.StatusNoContent)
}

func (b *Brain) postMessage(w http.ResponseWriter, r *http.Request, c *fakeChat) {
	var in chat.MessageRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil || in.Text == "" || in.MessageID == "" {
		fail(w, http.StatusBadRequest, chat.CodeBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.WithSource && c.Source == nil {
		fail(w, http.StatusConflict, chat.CodeNotReady)
		return
	}
	for _, m := range c.Messages {
		if m.MessageID == in.MessageID {
			w.WriteHeader(http.StatusAccepted)
			return
		}
	}
	if busy(w, c) {
		return
	}
	c.Messages = append(c.Messages, in)
	_, _ = c.emit(chat.TypeMessage, chat.Message{ID: in.MessageID, Role: "user", Text: in.Text})
	w.WriteHeader(http.StatusAccepted)
}

func (b *Brain) events(w http.ResponseWriter, r *http.Request, c *fakeChat) {
	after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
	if last, err := strconv.ParseUint(r.Header.Get("Last-Event-ID"), 10, 64); err == nil {
		after = last
	}
	flusher := w.(http.Flusher)
	b.mu.Lock()
	drop := b.drop
	b.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	heartbeat := time.NewTicker(chat.HeartbeatInterval)
	defer heartbeat.Stop()
	for {
		b.mu.Lock()
		events, changed := c.events, c.changed
		b.mu.Unlock()
		for ; after < uint64(len(events)); after++ {
			if chat.WriteEvent(w, events[after]) != nil {
				return
			}
		}
		flusher.Flush()
		select {
		case <-changed:
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
		case <-drop:
			return
		case <-r.Context().Done():
			return
		}
	}
}

// emitAttachments emits the list, with the lock held by the caller.
func (c *fakeChat) emitAttachments() {
	list := chat.Attachments{Files: []chat.Attachment{}}
	for _, id := range slices.Sorted(maps.Keys(c.Attachments)) {
		list.Files = append(list.Files, chat.Attachment{ID: id, Name: c.names[id], Size: int64(len(c.Attachments[id]))})
	}
	_, _ = c.emit(chat.TypeAttachments, list)
}

func (b *Brain) putAttachment(w http.ResponseWriter, r *http.Request, c *fakeChat) {
	r.Body = http.MaxBytesReader(w, r.Body, chat.MaxAttachmentBytes+1<<20)
	id := r.PathValue("id")
	file, header, err := r.FormFile("file")
	if err != nil || !chat.ValidID(id) {
		fail(w, http.StatusBadRequest, chat.CodeBadRequest)
		return
	}
	defer func() { _ = file.Close() }()
	data, failure := readAll(file, chat.MaxAttachmentBytes)
	if failure != nil {
		chat.WriteError(w, *failure)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	old, repeated := c.Attachments[id]
	switch {
	case repeated && !bytes.Equal(old, data):
		fail(w, http.StatusConflict, chat.CodeConflict)
		return
	case !repeated && len(c.Attachments) >= chat.MaxAttachments:
		fail(w, http.StatusRequestEntityTooLarge, chat.CodeTooLarge)
		return
	case !repeated:
		c.Attachments[id], c.names[id] = data, header.Filename
		c.emitAttachments()
	}
	w.WriteHeader(http.StatusAccepted)
}

func (b *Brain) removeAttachment(w http.ResponseWriter, r *http.Request, c *fakeChat) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := c.Attachments[r.PathValue("id")]; ok {
		delete(c.Attachments, r.PathValue("id"))
		c.emitAttachments()
	}
	w.WriteHeader(http.StatusAccepted)
}

func (b *Brain) getArchive(w http.ResponseWriter, r *http.Request, c *fakeChat) {
	b.mu.Lock()
	data, name, format := c.archive, c.archiveName, c.archiveFormat
	cut := int64(-1)
	if data != nil && len(b.cuts) > 0 {
		cut, b.cuts = b.cuts[0], b.cuts[1:]
	}
	b.mu.Unlock()
	if data == nil {
		fail(w, http.StatusConflict, chat.CodeNotReady)
		return
	}
	sum := sha256.Sum256(data)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("ETag", strconv.Quote(hex.EncodeToString(sum[:])))
	w.Header().Set(chat.HeaderArchiveFormat, format)
	w.Header().Set(chat.HeaderReprDigest, chat.FormatDigest(sum))
	if cut >= 0 {
		w = &cutWriter{ResponseWriter: w, left: cut}
	}
	// ServeContent does the ranges, If-Range and Content-Length.
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

// cutWriter breaks the connection off in the middle of an answer.
type cutWriter struct {
	http.ResponseWriter
	left int64
}

func (w *cutWriter) Write(p []byte) (int, error) {
	if int64(len(p)) < w.left {
		w.left -= int64(len(p))
		return w.ResponseWriter.Write(p)
	}
	_, _ = w.ResponseWriter.Write(p[:w.left])
	w.ResponseWriter.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

func (b *Brain) save(w http.ResponseWriter, r *http.Request, c *fakeChat) {
	var in chat.SaveRequest
	b.outcome(w, r, c, &in, func() bool { return in.ExerciseID != "" }, func() {
		c.Saved = append(c.Saved, in.ExerciseID)
		_, _ = c.emit(chat.TypeSaved, chat.Saved(in))
	})
}

func (b *Brain) saveFailed(w http.ResponseWriter, r *http.Request, c *fakeChat) {
	var in chat.SaveFailure
	b.outcome(w, r, c, &in, func() bool { return in.Code != "" }, func() {
		c.SaveFailures = append(c.SaveFailures, in)
		_, _ = c.emit(chat.TypeSaveFailed, in)
	})
}

func (b *Brain) checked(w http.ResponseWriter, r *http.Request, c *fakeChat) {
	var in run.CheckRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil || in.CheckID == "" ||
		len(in.Reports) == 0 || len(in.Reports) > run.MaxReports {
		fail(w, http.StatusBadRequest, chat.CodeBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if slices.ContainsFunc(c.Checks, func(one run.CheckRequest) bool { return one.CheckID == in.CheckID }) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if c.archive == nil {
		fail(w, http.StatusConflict, chat.CodeNotReady)
		return
	}
	if busy(w, c) {
		return
	}
	c.Checks = append(c.Checks, in)
	short := chat.Check{ID: in.CheckID}
	for _, one := range in.Reports {
		short.Tasks = append(short.Tasks, one.Checked())
	}
	_, _ = c.emit(chat.TypeCheck, short)
	w.WriteHeader(http.StatusAccepted)
}

func (b *Brain) outcome(w http.ResponseWriter, r *http.Request, c *fakeChat, into any, valid func() bool, apply func()) {
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(into) != nil || !valid() {
		fail(w, http.StatusBadRequest, chat.CodeBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.archive == nil {
		fail(w, http.StatusConflict, chat.CodeNotReady)
		return
	}
	apply()
	w.WriteHeader(http.StatusAccepted)
}
