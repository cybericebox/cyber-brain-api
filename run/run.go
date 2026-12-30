// Package run has what is said between a client and one run (api/run.openapi.yaml): the events of the run and what the client
// answers.
package run

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/cybericebox/cyber-brain-api/chat"
)

// BasePath is where the runs are served.
const BasePath = "/v2/runs/"

// MaxTextBytes is the most the text of a task may have.
const MaxTextBytes = 512 << 10

// Type is the type of an event.
type Type string

// The types. A server may add more; a client passes over what it does not know.
const (
	TypeStep   Type = "step"
	TypeAnswer Type = "answer"
	// TypeResult is the last event of a run.
	TypeResult Type = "result"
)

// Event is one entry of a run. Seq counts from 1 without gaps.
type Event struct {
	Seq  uint64
	Type Type
	Data json.RawMessage
}

// Step is one step of the run.
type Step struct {
	Number int    `json:"number"`
	Kind   string `json:"kind"`
	Label  string `json:"label"`
	// Preview is the beginning of what the step brought.
	Preview string `json:"preview,omitempty"`
	// Tokens are all tokens of the run so far.
	Tokens int       `json:"tokens"`
	At     time.Time `json:"at"`
}

// Answer is an answer the client judges. The run waits for it.
type Answer struct {
	Number int    `json:"number"`
	Value  string `json:"value"`
}

// Result is how the run ended.
type Result struct {
	// Verdict is a short word for the end; Solved says whether an answer was accepted.
	Verdict    string `json:"verdict"`
	Solved     bool   `json:"solved"`
	Answer     string `json:"answer,omitempty"`
	Steps      int    `json:"steps"`
	Tokens     int    `json:"tokens"`
	DurationMS int64  `json:"duration_ms"`
	// CleanEnd is false when something else than the task ended the run: it says nothing about the task then. Reason says what
	// it was, in a few words.
	CleanEnd bool   `json:"clean_end"`
	Reason   string `json:"reason,omitempty"`
	// ExpectedMinutes is an estimate of how long a person of the level of the task needs for it, not how long the run took; 0
	// when there is none.
	ExpectedMinutes int `json:"expected_minutes,omitempty"`
}

// Decode gives the *Step, *Answer or *Result of the event, nil for a type this version does not know.
func (e Event) Decode() (any, error) {
	var out any
	switch e.Type {
	case TypeStep:
		out = &Step{}
	case TypeAnswer:
		out = &Answer{}
	case TypeResult:
		out = &Result{}
	default:
		return nil, nil //nolint:nilnil // as documented: there is nothing to decode it into
	}
	if err := json.Unmarshal(e.Data, out); err != nil {
		return nil, fmt.Errorf("run: event %d %s: %w", e.Seq, e.Type, err)
	}
	return out, nil
}

// Judgement is what an answer is worth.
type Judgement string

// The judgements.
const (
	Accepted Judgement = "accepted"
	Rejected Judgement = "rejected"
	// Unknown: the answer could not be checked. It ends the run without saying anything about the task.
	Unknown Judgement = "unknown"
)

// StartRequest is the body of POST start.
type StartRequest struct {
	Text string `json:"text"`
}

// NetworkRequest is the body of PUT network.
type NetworkRequest struct {
	// WireGuard is the text of a client's configuration, with its private key.
	WireGuard string `json:"wireguard"`
}

// JudgeRequest is the body of POST answers/{number}.
type JudgeRequest struct {
	Judgement Judgement `json:"judgement"`
}

// CodeStarted is the code of a refusal: the run was started before.
const CodeStarted chat.Code = "started"
