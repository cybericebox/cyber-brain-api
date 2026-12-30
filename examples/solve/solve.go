// Package solve shows a run: Cyber Brain works through a task, the client judges the answers.
package solve

import (
	"context"
	"fmt"

	"github.com/cybericebox/cyber-brain-api/client"
	"github.com/cybericebox/cyber-brain-api/run"
)

// solve lets Cyber Brain work through a task. isRight knows the right answer.
func solve(ctx context.Context, c *client.Client, requestID string, isRight func(string) bool) error {
	one, err := c.StartRun(ctx, "person-1", requestID) // the same request id gives the same run
	if err != nil {
		return err // client.LimitOf: as many runs as there may be
	}
	defer func() { _, _ = one.End(context.WithoutCancel(ctx)) }() // a finished run still takes its place
	if err = one.Start(ctx, "The text of the task"); err != nil { // PutFile before it, when there are files
		return err
	}
	for event, err := range one.Events(ctx, 0) {
		if err != nil {
			return err
		}
		payload, err := event.Decode()
		if err != nil {
			return err
		}
		switch v := payload.(type) {
		case *run.Answer:
			judgement := run.Rejected
			if isRight(v.Value) {
				judgement = run.Accepted
			}
			if err = one.Judge(ctx, v.Number, judgement); err != nil {
				return err
			}
		case *run.Result:
			fmt.Println(v.Verdict, v.Solved)
		}
	}
	return ctx.Err()
}
