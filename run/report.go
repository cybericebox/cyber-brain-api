package run

import (
	"unicode/utf8"

	"github.com/cybericebox/cyber-brain-api/chat"
)

const (
	// MaxReports is how many runs one check may have.
	MaxReports = 20
	// maxSteps and maxPreview are how much of a run a Recorder keeps: the beginning and the end say the most.
	maxSteps   = 40
	maxPreview = 800
)

// Report is a finished run as a chat is told of it (client.Chat.Checked).
type Report struct {
	// Task is the name of the task in the module, Variant counts from 1 and is 0 when the module has one.
	Task    string        `json:"task"`
	Variant int           `json:"variant,omitempty"`
	Answers []GivenAnswer `json:"answers,omitempty"`
	Steps   []Step        `json:"steps,omitempty"`
	Result  Result        `json:"result"`
}

// GivenAnswer is an answer with what it was worth.
type GivenAnswer struct {
	Value     string    `json:"value"`
	Judgement Judgement `json:"judgement"`
}

// CheckRequest is the body of POST checks of a chat.
type CheckRequest struct {
	CheckID string   `json:"check_id"`
	Reports []Report `json:"reports"`
}

// Checked is the report in short, as the chat shows it.
func (r Report) Checked() chat.CheckedTask {
	return chat.CheckedTask{
		Task: r.Task, Variant: r.Variant, Verdict: r.Result.Verdict, Solved: r.Result.Solved, CleanEnd: r.Result.CleanEnd,
		Steps: r.Result.Steps, DurationMS: r.Result.DurationMS,
	}
}

// Recorder makes the Report of a run from its events: give it every event and every judgement. The zero value is ready; it is
// not safe for concurrent use.
type Recorder struct {
	first, last []Step
	answers     []GivenAnswer
	result      *Result
}

// Add takes one event. The same one again, as after a lost stream, does no harm.
func (r *Recorder) Add(e Event) error {
	payload, err := e.Decode()
	if err != nil {
		return err
	}
	switch v := payload.(type) {
	case *Step:
		r.step(*v)
	case *Answer:
		for len(r.answers) < v.Number {
			r.answers = append(r.answers, GivenAnswer{Judgement: Unknown})
		}
		if v.Number > 0 {
			r.answers[v.Number-1].Value = v.Value
		}
	case *Result:
		r.result = v
	}
	return nil
}

func (r *Recorder) step(s Step) {
	s.Preview = shorten(s.Preview)
	for _, kept := range [][]Step{r.first, r.last} {
		for i := range kept {
			if kept[i].Number == s.Number {
				kept[i] = s
				return
			}
		}
	}
	if len(r.first) < maxSteps/4 {
		r.first = append(r.first, s)
		return
	}
	if r.last = append(r.last, s); len(r.last) > maxSteps-maxSteps/4 {
		r.last = r.last[1:]
	}
}

// Judged takes the judgement given to an answer.
func (r *Recorder) Judged(answer int, judgement Judgement) {
	if answer > 0 && answer <= len(r.answers) {
		r.answers[answer-1].Judgement = judgement
	}
}

// Report is the run so far; ok is false until its result is there.
func (r *Recorder) Report(task string, variant int) (report Report, ok bool) {
	if r.result == nil {
		return Report{}, false
	}
	steps := append(append([]Step{}, r.first...), r.last...)
	return Report{
		Task: task, Variant: variant, Answers: append([]GivenAnswer{}, r.answers...), Steps: steps, Result: *r.result,
	}, true
}

// shorten keeps the beginning and the end of a text.
func shorten(text string) string {
	if len(text) <= maxPreview {
		return text
	}
	head, tail := maxPreview/2, len(text)-maxPreview/2
	for head > 0 && !utf8.RuneStart(text[head]) {
		head--
	}
	for tail < len(text) && !utf8.RuneStart(text[tail]) {
		tail++
	}
	return text[:head] + "\n…\n" + text[tail:]
}
