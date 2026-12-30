package solve

import (
	"context"
	"testing"
	"time"

	"github.com/cybericebox/cyber-brain-api/braintest"
	"github.com/cybericebox/cyber-brain-api/client"
	"github.com/cybericebox/cyber-brain-api/run"
)

func TestSolve(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	brain := braintest.Start(t)
	credentials, err := client.Enroll(ctx, client.EnrollConfig{
		ControllerAddress: brain.ControllerAddress, CAPEM: brain.CAPEM, Token: brain.Token,
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(client.Config{ControllerAddress: brain.ControllerAddress, Credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()

	const request = "request"
	one, err := c.StartRun(ctx, "person-1", request)
	if err != nil {
		t.Fatal(err)
	}
	id := one.Ref().ID
	done := make(chan error, 1)
	go func() {
		done <- solve(ctx, c, request, func(answer string) bool { return answer == "right" })
	}()
	wait := func(what string, holds func(braintest.Run) bool) {
		t.Helper()
		for {
			if known, _ := brain.Run(id); holds(known) {
				return
			}
			select {
			case err := <-done:
				t.Fatalf("it ended before %s: %v", what, err)
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	wait("the start", func(r braintest.Run) bool { return r.Text != "" })
	if _, err = brain.EmitAnswer(id, "right"); err != nil {
		t.Fatal(err)
	}
	wait("the judgement", func(r braintest.Run) bool { return r.Judgements[1] == run.Accepted })
	if err = brain.FinishRun(id, run.Result{Verdict: "solved", Solved: true, CleanEnd: true}); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if known, _ := brain.Run(id); !known.Ended {
		t.Fatal("the run was not ended")
	}
}
