package client_test

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/cybericebox/cyber-brain-api/chat"
	"github.com/cybericebox/cyber-brain-api/client"
	"github.com/cybericebox/cyber-brain-api/run"
)

func text(s string) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(s)), nil }
}

func TestARunFromStartToEnd(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	brain.SetRunDelay(300 * time.Millisecond)
	brain.SetRunUse(1200, 0.25)
	brain.FailController(codes.Unavailable)
	one, err := c.StartRun(ctx, "author", "request")
	if err != nil {
		t.Fatal(err)
	}
	ref := one.Ref()
	if again, err := c.StartRun(ctx, "author", "request"); err != nil || again.Ref() != ref || ref.EndsAt.IsZero() {
		t.Fatalf("%+v, %v; want %+v", again, err, ref)
	}
	if one, err = c.Run(ref); err != nil { // as after a restart of the client
		t.Fatal(err)
	}

	for name, data := range map[string]string{"a task/тест #1.txt": "content", "empty": ""} {
		if err = one.PutFile(ctx, name, int64(len(data)), text(data)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", "../up", "/etc/passwd", "a//b", "a/../b"} {
		if err = one.PutFile(ctx, name, 1, text("x")); !errors.Is(err, chat.ErrBadRequest) {
			t.Errorf("%q: %v", name, err)
		}
	}
	brain.RefuseNetwork(true)
	if err = one.JoinNetwork(ctx, "a configuration"); !errors.Is(err, chat.ErrNoNetwork) {
		t.Fatalf("a network that does not answer: %v", err)
	}
	brain.RefuseNetwork(false)
	if err = one.JoinNetwork(ctx, ""); !errors.Is(err, chat.ErrBadRequest) {
		t.Fatalf("an empty configuration: %v", err)
	}
	if err = one.JoinNetwork(ctx, "a configuration"); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the answer to the first may have been lost
		if err = one.Start(ctx, "find the flag"); err != nil {
			t.Fatal(err)
		}
	}
	if known, _ := brain.Run(ref.ID); known.Text != "find the flag" || known.Network != "a configuration" || len(known.Files) != 2 ||
		string(known.Files["a task/тест #1.txt"]) != "content" {
		t.Fatalf("%+v", known)
	}

	if err = brain.EmitStep(ref.ID, run.Step{Number: 1, Kind: "read", Label: "a file", Tokens: 7}); err != nil {
		t.Fatal(err)
	}
	if _, err = brain.EmitAnswer(ref.ID, "wrong"); err != nil {
		t.Fatal(err)
	}
	var seen []run.Type
	var result *run.Result
	for event, err := range one.Events(ctx, 0) {
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, event.Type)
		payload, err := event.Decode()
		if err != nil {
			t.Fatal(err)
		}
		switch v := payload.(type) {
		case *run.Answer:
			judgement := run.Rejected
			if v.Value == "right" {
				judgement = run.Accepted
			}
			for range 2 {
				if err = one.Judge(ctx, v.Number, judgement); err != nil {
					t.Fatal(err)
				}
			}
			if err = one.Judge(ctx, v.Number, run.Unknown); !errors.Is(err, chat.ErrConflict) {
				t.Fatalf("judged otherwise: %v", err)
			}
			if judgement == run.Rejected {
				brain.DropStreams()
				_, err = brain.EmitAnswer(ref.ID, "right")
			} else {
				err = brain.FinishRun(ref.ID, run.Result{Verdict: "solved", Solved: true, CleanEnd: true})
			}
			if err != nil {
				t.Fatal(err)
			}
		case *run.Result:
			result = v
		}
	}
	if len(seen) != 4 || result == nil || !result.Solved || !result.CleanEnd {
		t.Fatalf("%v, %+v", seen, result)
	}

	used, err := one.End(ctx)
	if err != nil || used.GetTokens() != 1200 || used.GetCost() != 0.25 {
		t.Fatalf("%v, %v", used, err)
	}
	if used, err = one.End(ctx); err != nil || used.GetTokens() != 0 {
		t.Fatalf("ended again: %v, %v", used, err)
	}
	if err = one.Stop(ctx); !errors.Is(err, chat.ErrAsleep) {
		t.Fatalf("a run that is over: %v", err)
	}
}

func TestRefusalsOfARun(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	brain.RefuseByLimit(chat.LimitRuns, 1)
	_, err := c.StartRun(ctx, "author", "")
	if limit, most := client.LimitOf(err); limit != chat.LimitRuns || most != 1 {
		t.Fatalf("%v", err)
	}
	one, err := c.StartRun(ctx, "author", "")
	if err != nil {
		t.Fatal(err)
	}
	for range one.Events(ctx, 0) {
		break
	}
	for _, err := range one.Events(ctx, 0) {
		if !errors.Is(err, chat.ErrNotReady) {
			t.Fatalf("the events before the start: %v", err)
		}
	}
	if err = one.Start(ctx, "  "); !errors.Is(err, chat.ErrBadRequest) {
		t.Fatalf("without a text: %v", err)
	}
	ref := one.Ref()
	ref.Subject = "somebody"
	other, err := c.Run(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err = other.Start(ctx, "t"); !errors.Is(err, chat.ErrNotFound) {
		t.Fatalf("the run of another subject: %v", err)
	}
}
