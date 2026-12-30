package client_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/cybericebox/cyber-brain-api/braintest"
	"github.com/cybericebox/cyber-brain-api/chat"
	"github.com/cybericebox/cyber-brain-api/client"
	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
	"github.com/cybericebox/cyber-brain-api/run"
)

const subject = "subject-1"

var fastRetry = client.Retry{Attempts: 4, MinDelay: time.Millisecond, MaxDelay: 5 * time.Millisecond}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func enroll(t *testing.T, brain *braintest.Brain) client.Credentials {
	t.Helper()
	credentials, err := client.Enroll(testContext(t), client.EnrollConfig{
		ControllerAddress: brain.ControllerAddress, CAPEM: brain.CAPEM, Token: brain.Token,
	})
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	return credentials
}

func connect(t *testing.T) (*braintest.Brain, *client.Client) {
	t.Helper()
	brain := braintest.Start(t)
	c, err := client.New(client.Config{ControllerAddress: brain.ControllerAddress, Credentials: enroll(t, brain), Retry: fastRetry})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return brain, c
}

func open(t *testing.T, c *client.Client, opts client.OpenOptions) *client.Chat {
	t.Helper()
	ch, err := c.OpenChat(testContext(t), subject, opts)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return ch
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestEnrollAndRenew(t *testing.T) {
	brain := braintest.Start(t)
	credentials := enroll(t, brain)
	leaf, err := credentials.Leaf()
	must(t, err)
	if leaf.Subject.CommonName != braintest.Tenant {
		t.Fatalf("tenant %q", leaf.Subject.CommonName)
	}
	for at, want := range map[time.Time]bool{leaf.NotBefore.Add(19 * 24 * time.Hour): false, leaf.NotBefore.Add(21 * 24 * time.Hour): true} {
		due, dueErr := credentials.RenewDue(at)
		must(t, dueErr)
		if due != want {
			t.Fatalf("RenewDue(%s) = %v", at, due)
		}
	}

	_, err = client.Enroll(testContext(t), client.EnrollConfig{ControllerAddress: brain.ControllerAddress, CAPEM: brain.CAPEM, Token: brain.Token})
	if !errors.Is(err, chat.ErrUnauthenticated) {
		t.Fatalf("a used token: %v", err)
	}

	c, err := client.New(client.Config{ControllerAddress: brain.ControllerAddress, Credentials: credentials, Retry: fastRetry})
	must(t, err)
	defer func() { _ = c.Close() }()
	renewed, err := c.Renew(testContext(t))
	must(t, err)
	if bytes.Equal(renewed.CertificatePEM, credentials.CertificatePEM) || !bytes.Equal(renewed.KeyPEM, credentials.KeyPEM) {
		t.Fatal("a renewal is a new certificate for the same key")
	}
}

func TestEnrollRefusesAnUnknownAuthority(t *testing.T) {
	brain, other := braintest.Start(t), braintest.Start(t)
	_, err := client.Enroll(testContext(t), client.EnrollConfig{ControllerAddress: brain.ControllerAddress, CAPEM: other.CAPEM, Token: brain.Token})
	if !errors.Is(err, chat.ErrUnreachable) {
		t.Fatalf("got %v", err)
	}
}

func TestARefusalByALimitIsToldAtOnce(t *testing.T) {
	brain := braintest.Start(t)
	c, err := client.New(client.Config{
		ControllerAddress: brain.ControllerAddress, Credentials: enroll(t, brain), Retry: fastRetry,
	})
	must(t, err)
	defer func() { _ = c.Close() }()

	brain.RefuseByLimit(chat.LimitChats, 10)
	_, err = c.OpenChat(testContext(t), subject, client.OpenOptions{})
	if limit, most := client.LimitOf(err); limit != chat.LimitChats || most != 10 || !errors.Is(err, chat.ErrRateLimited) {
		t.Fatalf("%q %d %v", limit, most, err)
	}
	ch := open(t, c, client.OpenOptions{})
	brain.RefuseByLimit(chat.LimitDisk, 0)
	_, err = c.WakeChat(testContext(t), subject, ch.Ref().ID)
	if limit, most := client.LimitOf(err); limit != chat.LimitDisk || most != 0 {
		t.Fatalf("%q %d %v", limit, most, err)
	}
	for _, other := range []error{nil, chat.ErrRateLimited, status.Error(codes.ResourceExhausted, "calls")} {
		if limit, _ := client.LimitOf(other); limit != "" {
			t.Fatalf("%v is taken for the limit %q", other, limit)
		}
	}
}

func TestControllerRetriesAndTypedErrors(t *testing.T) {
	brain := braintest.Start(t)
	enrolled := enroll(t, brain)
	c, err := client.New(client.Config{ControllerAddress: brain.ControllerAddress, Credentials: enrolled, Retry: fastRetry})
	must(t, err)
	defer func() { _ = c.Close() }()
	ctx := testContext(t)

	brain.FailController(codes.Unavailable, codes.ResourceExhausted)
	ch := open(t, c, client.OpenOptions{RequestID: "one"})
	if again := open(t, c, client.OpenOptions{RequestID: "one"}); again.Ref().ID != ch.Ref().ID {
		t.Fatal("a repeated request_id opened another chat")
	}

	// Opening waits by time, not by the number of tries.
	brain.FailController(slices.Repeat([]codes.Code{codes.Unavailable}, 2*fastRetry.Attempts)...)
	open(t, c, client.OpenOptions{})

	short, err := client.New(client.Config{
		ControllerAddress: brain.ControllerAddress, Credentials: enrolled, Retry: fastRetry, WakeTimeout: 30 * time.Millisecond,
	})
	must(t, err)
	defer func() { _ = short.Close() }()
	brain.FailController(slices.Repeat([]codes.Code{codes.Unavailable}, 1000)...)
	_, err = short.OpenChat(ctx, subject, client.OpenOptions{})
	if !errors.Is(err, chat.ErrUnavailable) || status.Code(err) != codes.Unavailable {
		t.Fatalf("got %v", err)
	}
	brain.ClearFailures()

	ideas, err := c.ListIdeas(ctx)
	if err != nil || len(ideas) != 0 {
		t.Fatal(ideas, err)
	}

	_, err = c.WakeChat(ctx, "somebody else", ch.Ref().ID)
	if !errors.Is(err, chat.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	must(t, ch.Close(ctx))
	must(t, ch.Close(ctx))

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = c.ListIdeas(cancelled); status.Code(err) != codes.Canceled {
		t.Fatalf("got %v", err)
	}
}

func TestAChatFromSourceToSave(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	ch := open(t, c, client.OpenOptions{WithSource: true})
	id := ch.Ref().ID

	if err := ch.Send(ctx, "hello", ""); !errors.Is(err, chat.ErrNotReady) {
		t.Fatalf("a message while loading: %v", err)
	}
	source := client.BytesSource("example/1", []byte("source archive"))
	must(t, ch.PutSource(ctx, source))
	must(t, ch.PutSource(ctx, source))
	if err := ch.PutSource(ctx, client.BytesSource("example/1", []byte("other"))); !errors.Is(err, chat.ErrConflict) {
		t.Fatalf("another source: %v", err)
	}

	must(t, ch.Send(ctx, "hello", "m1"))
	must(t, ch.Send(ctx, "hello", "m1"))
	if err := ch.Start(ctx); !errors.Is(err, chat.ErrNotReady) {
		t.Fatalf("a start without an agreed module: %v", err)
	}
	_, emitErr := brain.Emit(id, chat.TypeStatus, chat.Status{Status: chat.StatusReady})
	must(t, emitErr)
	must(t, ch.Start(ctx))
	if err := ch.Start(ctx); !errors.Is(err, chat.ErrBusy) {
		t.Fatalf("a start while building: %v", err)
	}
	if err := ch.Send(ctx, "more", "m2"); !errors.Is(err, chat.ErrBusy) {
		t.Fatalf("a message while building: %v", err)
	}
	// A repeat of a taken message is taken again, also while it works.
	must(t, ch.Send(ctx, "hello", "m1"))
	must(t, ch.Stop(ctx))
	notes := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("notes")), nil }
	for range 2 {
		_, err := ch.PutAttachment(ctx, "a1", "notes.txt", notes)
		must(t, err)
	}
	_, err := ch.PutAttachment(ctx, "a1", "notes.txt", func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("other")), nil })
	if !errors.Is(err, chat.ErrConflict) {
		t.Fatalf("the same id with other bytes: %v", err)
	}
	state, _ := brain.Chat(id)
	if len(state.Messages) != 1 || state.Starts != 1 || state.Stops != 1 || len(state.Attachments) != 1 || string(state.Attachments["a1"]) != "notes" ||
		string(state.Source) != "source archive" || state.SourceFormat != "example/1" {
		t.Fatalf("%+v", state)
	}
	must(t, ch.RemoveAttachment(ctx, "a1"))
	must(t, ch.RemoveAttachment(ctx, "a1"))

	if _, err := ch.Archive(ctx); !errors.Is(err, chat.ErrNotReady) {
		t.Fatalf("an archive too early: %v", err)
	}
	must(t, brain.SetArchive(id, "module.zip", "example/1", []byte("finished module")))
	archive, err := ch.Archive(ctx)
	must(t, err)
	data, err := io.ReadAll(archive)
	must(t, err)
	must(t, archive.Close())
	if string(data) != "finished module" || archive.Name != "module.zip" || archive.Format != "example/1" || archive.Size != int64(len(data)) {
		t.Fatalf("%q %+v", data, archive)
	}

	must(t, ch.SaveFailed(ctx, chat.SaveFailure{Code: "90201", Message: "refused", Context: map[string]any{"field": "name"}}))
	must(t, ch.Saved(ctx, "exercise-1"))
	state, _ = brain.Chat(id)
	report := run.Report{Task: "site", Result: run.Result{Verdict: "gave_up", CleanEnd: true, Steps: 9}}
	for range 2 { // the answer to the first may have been lost
		must(t, ch.Checked(ctx, "check-1", []run.Report{report}))
	}
	if err := ch.Checked(ctx, "check-2", nil); !errors.Is(err, chat.ErrBadRequest) {
		t.Fatalf("a check of nothing: %v", err)
	}
	state, _ = brain.Chat(ch.Ref().ID)
	if len(state.Checks) != 1 || state.Checks[0].Reports[0].Result.Steps != 9 {
		t.Fatalf("the checks: %+v", state.Checks)
	}
	if !slices.Equal(state.Saved, []string{"exercise-1"}) || state.SaveFailures[0].Context["field"] != "name" {
		t.Fatalf("%+v", state)
	}
}

func TestRetriesOfChatCalls(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	ch := open(t, c, client.OpenOptions{})
	unavailable := chat.Error{Status: http.StatusServiceUnavailable, Code: chat.CodeUnavailable}

	brain.FailChat(unavailable, unavailable)
	must(t, ch.Send(ctx, "hello", ""))

	// An upload carries its id, so it is repeated too. A body that cannot be read again reports the first failure.
	brain.FailChat(unavailable)
	_, err := ch.PutAttachment(ctx, "", "a.txt", func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("a")), nil })
	must(t, err)
	brain.FailChat(unavailable)
	reads := 0
	_, err = ch.PutAttachment(ctx, "", "b.txt", func() (io.ReadCloser, error) {
		if reads++; reads > 1 {
			return nil, errors.New("read once")
		}
		return io.NopCloser(strings.NewReader("b")), nil
	})
	if !errors.Is(err, chat.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}

	// The answer of a start was lost: the retry finds the chat building, which is what was asked.
	brain.FailChat(unavailable)
	_, emitErr := brain.Emit(ch.Ref().ID, chat.TypeStatus, chat.Status{Status: chat.StatusWorking})
	must(t, emitErr)
	must(t, ch.Start(ctx))
	_, emitErr = brain.Emit(ch.Ref().ID, chat.TypeStatus, chat.Status{Status: chat.StatusReady})
	must(t, emitErr)

	brain.FailChat(chat.Error{Status: http.StatusBadRequest, Code: chat.CodeBadRequest})
	if err = ch.Start(ctx); !errors.Is(err, chat.ErrBadRequest) {
		t.Fatalf("got %v", err)
	}
	if err = ch.Send(ctx, strings.Repeat("a", chat.MaxMessageBytes+1), ""); !errors.Is(err, chat.ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestASleepingChatIsWokenByAnActionAndFollowed(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	ch := open(t, c, client.OpenOptions{})
	id, first := ch.Ref().ID, ch.Ref().Address
	var stored []client.ChatRef
	ch.OnAddress(func(ref client.ChatRef) { stored = append(stored, ref) })

	brain.Sleep(id)
	for _, err := range ch.Events(ctx, 0) {
		if !errors.Is(err, chat.ErrAsleep) {
			t.Fatalf("reading must not wake: %v", err)
		}
	}
	must(t, ch.Send(ctx, "wake up", ""))

	// The chat moved: nothing answers at the old address, so the client asks the controller.
	brain.Move(id)
	must(t, ch.Stop(ctx))
	if len(stored) != 1 || stored[0].Address == first || ch.Ref() != stored[0] {
		t.Fatalf("stored %+v", stored)
	}
}

func TestEventsResumeAndEnd(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	ch := open(t, c, client.OpenOptions{})
	id := ch.Ref().ID

	var seqs []uint64
	var subjects []string
	for event, err := range ch.Events(ctx, 0) {
		must(t, err)
		seqs = append(seqs, event.Seq)
		payload, decodeErr := event.Decode()
		must(t, decodeErr)
		if step, ok := payload.(*chat.Step); ok {
			subjects = append(subjects, step.Subject.Name)
		}
		switch len(seqs) {
		case 1:
			_, emitErr := brain.Emit(id, chat.TypeStep, chat.Step{Key: "second", Status: chat.StepRunning, Subject: &chat.Subject{Kind: chat.SubjectDevice, Name: "web"}})
			must(t, emitErr)
		case 2:
			brain.DropStreams()
			_, emitErr := brain.Emit(id, chat.Type("from_the_future"), map[string]int{"x": 1})
			must(t, emitErr)
		case 3:
			if payload != nil {
				t.Fatalf("an unknown type decodes to nil, got %T", payload)
			}
			must(t, ch.Close(ctx))
		}
	}
	if !slices.Equal(seqs, []uint64{1, 2, 3, 4}) || !slices.Equal(subjects, []string{"web"}) {
		t.Fatalf("%v %v", seqs, subjects)
	}
}

func TestASilentStreamIsReopenedAndCancelEndsIt(t *testing.T) {
	brain := braintest.Start(t)
	c, err := client.New(client.Config{
		ControllerAddress: brain.ControllerAddress, Credentials: enroll(t, brain), Retry: fastRetry, IdleTimeout: 50 * time.Millisecond,
	})
	must(t, err)
	defer func() { _ = c.Close() }()
	ch := open(t, c, client.OpenOptions{})

	// Silent for longer than the idle timeout: reopened each time, and given up after the attempts.
	var last error
	seen := 0
	for _, err := range ch.Events(testContext(t), 0) {
		if err != nil {
			last = err
			continue
		}
		seen++
	}
	if seen != 1 || last == nil {
		t.Fatalf("%d events, %v", seen, last)
	}

	ctx, cancel := context.WithCancel(testContext(t))
	defer cancel()
	for _, err := range ch.Events(ctx, 0) {
		must(t, err)
		cancel()
	}
}

func TestBadAddresses(t *testing.T) {
	brain := braintest.Start(t)
	credentials := enroll(t, brain)
	for _, address := range []string{"", "host", "https://host:1", "user@host:1", "host:1/path"} {
		if _, err := client.New(client.Config{ControllerAddress: address, Credentials: credentials}); err == nil {
			t.Errorf("%q was accepted", address)
		}
	}
}

func TestAWokenChatIsWaitedForByTime(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	ch := open(t, c, client.OpenOptions{})
	id := ch.Ref().ID
	// Longer than all the tries of fastRetry together.
	brain.SetWakeDelay(150 * time.Millisecond)

	brain.Sleep(id)
	must(t, ch.Send(ctx, "hello", "m1"))

	brain.Sleep(id)
	must(t, ch.Wake(ctx))
	for _, err := range ch.Events(ctx, 0) {
		must(t, err)
		break
	}

	brain.Sleep(id)
	ended, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if err := ch.Stop(ended); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the context ends the wait: %v", err)
	}
}

func TestAWakeOfARemovedChatSaysNotFound(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	ch := open(t, c, client.OpenOptions{})
	// The address cannot tell, the controller can.
	brain.Sleep(ch.Ref().ID)
	brain.FailController(codes.NotFound)
	err := ch.Stop(ctx)
	if !errors.Is(err, chat.ErrNotFound) || errors.Is(err, chat.ErrAsleep) {
		t.Fatalf("got %v", err)
	}
}

func TestABrokenDownloadGoesOn(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	ch := open(t, c, client.OpenOptions{})
	module := bytes.Repeat([]byte("0123456789"), 100_000)
	must(t, brain.SetArchive(ch.Ref().ID, "module.zip", "example/1", module))

	brain.CutArchive(100_000, 300_000)
	archive, err := ch.Archive(ctx)
	must(t, err)
	data, err := io.ReadAll(archive)
	must(t, err)
	must(t, archive.Close())
	if !bytes.Equal(data, module) {
		t.Fatalf("%d bytes of %d", len(data), len(module))
	}

	// The file is another one when the download goes on.
	brain.CutArchive(100_000)
	archive, err = ch.Archive(ctx)
	must(t, err)
	defer func() { _ = archive.Close() }()
	must(t, brain.SetArchive(ch.Ref().ID, "module.zip", "example/1", bytes.Repeat([]byte("x"), len(module))))
	if _, err = io.ReadAll(archive); !errors.Is(err, chat.ErrConflict) {
		t.Fatalf("got %v", err)
	}
}

func TestSeveralAuthoritiesAreTrusted(t *testing.T) {
	brain, other := braintest.Start(t), braintest.Start(t)
	credentials := enroll(t, brain)
	credentials.CAPEM = append(slices.Clone(other.CAPEM), credentials.CAPEM...)
	c, err := client.New(client.Config{ControllerAddress: brain.ControllerAddress, Credentials: credentials, Retry: fastRetry})
	must(t, err)
	defer func() { _ = c.Close() }()
	_, err = c.ListIdeas(testContext(t))
	must(t, err)
}

func TestTheChatsOfAnAuthorAndWhenTheyGo(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	first, second := open(t, c, client.OpenOptions{}), open(t, c, client.OpenOptions{})
	if _, err := c.OpenChat(ctx, "somebody else", client.OpenOptions{}); err != nil {
		t.Fatal(err)
	}
	brain.Sleep(first.Ref().ID)
	before := first.Ref().RemoveAt
	must(t, first.Wake(ctx))
	if !first.Ref().RemoveAt.After(before) || before.Before(time.Now().Add(braintest.RemoveAfter-time.Minute)) {
		t.Fatalf("a use moves the date: %s, then %s", before, first.Ref().RemoveAt)
	}
	list, err := c.ListChats(ctx, subject)
	must(t, err)
	if len(list) != 2 || list[0].ChatRef != first.Ref() || list[1].ID != second.Ref().ID || list[1].OpenedAt.IsZero() {
		t.Fatalf("chats %+v", list)
	}
	brain.Sleep(second.Ref().ID)
	if list, err = c.ListChats(ctx, subject); err != nil || len(list) != 2 || !list[0].Awake || list[1].Awake {
		t.Fatalf("who is awake: %+v %v", list, err)
	}
	must(t, second.Close(ctx))
	if list, err = c.ListChats(ctx, subject); err != nil || len(list) != 1 {
		t.Fatalf("after a close: %+v %v", list, err)
	}
}

func TestCreationEventsAreReadFromAMark(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	for seq := range uint64(5) {
		brain.AddCreationEvents(&brainv2.CreationEvent{ChatId: "c", Seq: seq + 1, Event: &brainv2.CreationEvent_ModuleBuilt{
			ModuleBuilt: &brainv2.ModuleBuilt{Images: int32(seq)},
		}})
	}
	var seen []uint64
	mark, more := "", true
	for more {
		page, err := c.ListCreationEvents(ctx, mark, 2)
		must(t, err)
		for _, event := range page.GetEvents() {
			seen = append(seen, event.GetSeq())
		}
		mark, more = page.GetNext(), page.GetMore()
	}
	if !slices.Equal(seen, []uint64{1, 2, 3, 4, 5}) {
		t.Fatalf("seen %v", seen)
	}
	if page, err := c.ListCreationEvents(ctx, mark, 0); err != nil || len(page.GetEvents()) != 0 || page.GetNext() != mark || page.GetGap() {
		t.Fatalf("at the end: %v %v", page, err)
	}
	brain.DropCreationEvents(3)
	if page, err := c.ListCreationEvents(ctx, "", 0); err != nil || !page.GetGap() || page.GetEvents()[0].GetSeq() != 4 {
		t.Fatalf("after events went: %v %v", page, err)
	}
	if _, err := c.ListCreationEvents(ctx, "made up", 0); !errors.Is(err, chat.ErrBadRequest) {
		t.Fatalf("a made up mark: %v", err)
	}
}

func TestFiguresComeBeforeTheSource(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	ch := open(t, c, client.OpenOptions{WithSource: true})
	figures := []byte(`{"solve_rate":0.4}`)
	must(t, ch.PutFigures(ctx, figures))
	must(t, ch.PutFigures(ctx, figures))
	if err := ch.PutFigures(ctx, []byte(`{}`)); !errors.Is(err, chat.ErrConflict) {
		t.Fatalf("other figures: %v", err)
	}
	if known, _ := brain.Chat(ch.Ref().ID); !bytes.Equal(known.Figures, figures) {
		t.Fatalf("the chat has %s", known.Figures)
	}
	for _, bad := range []string{"", "[]", "null", "{"} {
		if err := ch.PutFigures(ctx, []byte(bad)); !errors.Is(err, chat.ErrBadRequest) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if err := open(t, c, client.OpenOptions{}).PutFigures(ctx, figures); !errors.Is(err, chat.ErrConflict) {
		t.Fatalf("a chat that edits nothing: %v", err)
	}
}
