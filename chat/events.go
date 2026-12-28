package chat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// Type is the type of an event.
type Type string

// The event types.
const (
	TypeStatus      Type = "status"
	TypeMessage     Type = "message"
	TypeDelta       Type = "delta"
	TypeMessageEnd  Type = "message_end"
	TypeSpec        Type = "spec"
	TypePlan        Type = "plan"
	TypeStep        Type = "step"
	TypeLog         Type = "log"
	TypeRun         Type = "run"
	TypeAction      Type = "action"
	TypeMeasure     Type = "measure"
	TypeArchive     Type = "archive"
	TypeAttachments Type = "attachments"
	TypeSaved       Type = "saved"
	TypeSaveFailed  Type = "save_failed"
	TypeError       Type = "error"
)

// The values of Status.Status.
const (
	StatusLoading = "loading"
	StatusTalking = "talking"
	StatusReady   = "ready"
	StatusWorking = "working"
	StatusDone    = "done"
	StatusFailed  = "failed"
	StatusStopped = "stopped"
	StatusClosed  = "closed"
)

// The stages of the work (Step.Key, Log.Key). A server may add more.
const (
	StepAuthor    = "author"
	StepBuild     = "build"
	StepProvision = "provision"
	StepConfigure = "configure"
	StepSnapshot  = "snapshot"
	StepExploit   = "exploit"
	StepTest      = "test"
	StepSolve     = "solve"
	StepGrade     = "grade"
	StepArchive   = "archive"
)

// The values of Step.Status.
const (
	StepPending = "pending"
	StepQueued  = "queued"
	StepRunning = "running"
	StepDone    = "done"
	StepError   = "error"
	StepSkipped = "skipped"
)

// The values of Subject.Kind.
const (
	SubjectDevice = "device"
	SubjectTask   = "task"
)

// Event is one entry of a chat. Data is the JSON object as the server sent it, so it can be passed on unchanged; Decode
// reads it.
type Event struct {
	Seq  uint64
	Type Type
	Data json.RawMessage
}

// The payloads of the events.
type (
	Status struct {
		Status    string `json:"status"`
		ExpiresAt string `json:"expires_at,omitempty"`
	}
	Message struct {
		ID   string `json:"id"`
		Role string `json:"role"`
		Text string `json:"text"`
		Code string `json:"code,omitempty"`
	}
	Delta struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	MessageEnd struct {
		ID string `json:"id"`
	}
	Spec struct {
		Name       string     `json:"name"`
		Story      string     `json:"story"`
		Kind       string     `json:"kind"`
		Category   string     `json:"category"`
		Difficulty string     `json:"difficulty"`
		Tags       []string   `json:"tags"`
		Tasks      []SpecTask `json:"tasks,omitempty"`
	}
	SpecTask struct {
		Kind       string   `json:"kind"`
		Name       string   `json:"name"`
		Answer     string   `json:"answer,omitempty"`
		Difficulty string   `json:"difficulty,omitempty"`
		Needs      []string `json:"needs,omitempty"`
	}
	Plan struct {
		Steps []string `json:"steps"`
	}
	// Subject is what a step or a log line is about; Variant counts from 1 and is absent when there is one.
	Subject struct {
		Kind    string `json:"kind"`
		Name    string `json:"name"`
		Variant int    `json:"variant,omitempty"`
	}
	Step struct {
		Key      string   `json:"key"`
		Status   string   `json:"status"`
		At       int64    `json:"at"`
		Error    string   `json:"error,omitempty"`
		Code     string   `json:"code,omitempty"`
		Attempt  int      `json:"attempt,omitempty"`
		Attempts int      `json:"attempts,omitempty"`
		Reason   string   `json:"reason,omitempty"`
		Subject  *Subject `json:"subject,omitempty"`
	}
	Log struct {
		Key     string   `json:"key"`
		Line    string   `json:"line"`
		Subject *Subject `json:"subject,omitempty"`
	}
	Run struct {
		Run     int    `json:"run"`
		Total   int    `json:"total"`
		Verdict string `json:"verdict,omitempty"`
		Actions int    `json:"actions,omitempty"`
	}
	// Action with a Key is a tool call within a stage; without one, an action of a test run.
	Action struct {
		Key     string `json:"key,omitempty"`
		Run     int    `json:"run,omitempty"`
		N       int    `json:"n"`
		Tool    string `json:"tool,omitempty"`
		Summary string `json:"summary"`
		Status  string `json:"status,omitempty"`
		At      int64  `json:"at,omitempty"`
		DeadEnd bool   `json:"dead_end,omitempty"`
		Thought string `json:"thought,omitempty"`
	}
	Measure struct {
		Runs          int      `json:"runs"`
		Solved        int      `json:"solved"`
		ActionsMedian *float64 `json:"actions_median"`
		Band          string   `json:"band,omitempty"`
		Calibrated    bool     `json:"calibrated"`
		AITrivial     bool     `json:"ai_trivial"`
		SolverVersion string   `json:"solver_version,omitempty"`
		Excluded      int      `json:"excluded,omitempty"`
	}
	Archive struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	Attachment struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	Attachments struct {
		Files []Attachment `json:"files"`
	}
	Saved struct {
		ExerciseID string `json:"exercise_id"`
	}
	Failure struct {
		Message string `json:"message"`
		// Code is stable, for example FailureInferenceNotSet; empty when there is nothing special to say.
		Code string `json:"code,omitempty"`
	}
)

// FailureInferenceNotSet is the Code of a Failure when nobody has said where the models come from: the author can only
// wait until it is set (InferenceSettings).
const FailureInferenceNotSet = "inference_not_set"

// NewEvent makes an event of a payload: its JSON object with "type" added. It is for servers and fakes.
func NewEvent(seq uint64, t Type, payload any) (Event, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Event{}, err
	}
	object := map[string]json.RawMessage{}
	if err = json.Unmarshal(raw, &object); err != nil {
		return Event{}, fmt.Errorf("chat: the payload of an event must be a JSON object: %w", err)
	}
	if object["type"], err = json.Marshal(t); err != nil {
		return Event{}, err
	}
	data, err := json.Marshal(object)
	return Event{Seq: seq, Type: t, Data: data}, err
}

// Decode returns the payload as a pointer to its type (*Status, *Step, ..., *SaveFailure for save_failed, *Failure for
// error). A type this version does not know gives nil and no error.
func (e Event) Decode() (any, error) {
	var out any
	switch e.Type {
	case TypeStatus:
		out = &Status{}
	case TypeMessage:
		out = &Message{}
	case TypeDelta:
		out = &Delta{}
	case TypeMessageEnd:
		out = &MessageEnd{}
	case TypeSpec:
		out = &Spec{}
	case TypePlan:
		out = &Plan{}
	case TypeStep:
		out = &Step{}
	case TypeLog:
		out = &Log{}
	case TypeRun:
		out = &Run{}
	case TypeAction:
		out = &Action{}
	case TypeMeasure:
		out = &Measure{}
	case TypeArchive:
		out = &Archive{}
	case TypeAttachments:
		out = &Attachments{}
	case TypeSaved:
		out = &Saved{}
	case TypeSaveFailed:
		out = &SaveFailure{}
	case TypeError:
		out = &Failure{}
	default:
		return nil, nil
	}
	if err := json.Unmarshal(e.Data, out); err != nil {
		return nil, fmt.Errorf("chat: event %d (%s): %w", e.Seq, e.Type, err)
	}
	return out, nil
}

// WriteEvent writes one server-sent frame. It is for servers; flushing is the caller's.
func WriteEvent(w io.Writer, e Event) error {
	var data bytes.Buffer
	if err := json.Compact(&data, e.Data); err != nil {
		return fmt.Errorf("chat: event %d: %w", e.Seq, err)
	}
	_, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, data.Bytes())
	return err
}
