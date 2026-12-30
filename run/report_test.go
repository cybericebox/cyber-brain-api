package run_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybericebox/cyber-brain-api/run"
)

func event(t *testing.T, kind run.Type, payload any) run.Event {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return run.Event{Type: kind, Data: data}
}

func TestARecordedRun(t *testing.T) {
	var r run.Recorder
	add := func(kind run.Type, payload any) {
		t.Helper()
		if err := r.Add(event(t, kind, payload)); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("я", 3000)
	for n := 1; n <= 100; n++ {
		add(run.TypeStep, run.Step{Number: n, Label: "look", Preview: long})
	}
	add(run.TypeStep, run.Step{Number: 1, Label: "look"}) // read again after a lost stream
	add(run.TypeStep, run.Step{Number: 100, Label: "the last"})
	add("something new", map[string]int{"a": 1})
	add(run.TypeAnswer, run.Answer{Number: 1, Value: "wrong"})
	r.Judged(1, run.Rejected)
	add(run.TypeAnswer, run.Answer{Number: 2, Value: "right"})
	r.Judged(2, run.Accepted)
	r.Judged(7, run.Accepted)
	if _, ok := r.Report("site", 0); ok {
		t.Fatal("a report without a result")
	}
	add(run.TypeResult, run.Result{Verdict: "solved", Solved: true, CleanEnd: true, Steps: 100, ExpectedMinutes: 25})

	got, ok := r.Report("site", 2)
	if !ok || len(got.Steps) != 40 || got.Steps[0].Number != 1 || got.Steps[39].Label != "the last" || got.Result.ExpectedMinutes != 25 ||
		got.Steps[10].Number != 71 || len(got.Steps[1].Preview) > 900 || !strings.Contains(got.Steps[1].Preview, "…") {
		t.Fatalf("%v, %d steps", ok, len(got.Steps))
	}
	if len(got.Answers) != 2 || got.Answers[0] != (run.GivenAnswer{Value: "wrong", Judgement: run.Rejected}) ||
		got.Answers[1].Judgement != run.Accepted {
		t.Fatalf("%+v", got.Answers)
	}
	if short := got.Checked(); !short.Solved || short.Task != "site" || short.Variant != 2 || short.Steps != 100 {
		t.Fatalf("%+v", short)
	}
}
