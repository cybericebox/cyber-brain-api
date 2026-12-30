package braintest

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/cybericebox/cyber-brain-api/chat"
	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
	"github.com/cybericebox/cyber-brain-api/run"
)

// Run is what the fake knows of one run. A test plays the run with EmitStep, EmitAnswer and FinishRun.
type Run struct {
	ID, Subject, Address string
	Files                map[string][]byte
	// Network is the configuration it joined the network of the task with, "" without one.
	Network string
	// Text is the text it was started with, "" before.
	Text       string
	Judgements map[int]run.Judgement
	Stops      int
	Ended      bool
}

const maxRunFile = 1 << 20

type fakeRun struct {
	Run
	server  *httptest.Server
	stream  *fakeChat // its events only
	answers int
	upAt    time.Time
}

// SetRunDelay makes the next runs answer not_up for that long, as ones that are slow to come up.
func (b *Brain) SetRunDelay(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.runDelay = d
}

// RefuseNetwork makes every run answer that the network of the task does not answer, until it is called with false.
func (b *Brain) RefuseNetwork(refuse bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.noNetwork = refuse
}

// SetRunUse sets what EndRun answers.
func (b *Brain) SetRunUse(tokens int64, cost float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.runUse = &brainv2.EndRunResponse{Tokens: tokens, Cost: cost}
}

// Run is a copy of what the fake knows of a run.
func (b *Brain) Run(id string) (Run, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.runs[id]
	if !ok {
		return Run{}, false
	}
	out := r.Run
	out.Files, out.Judgements = maps.Clone(r.Files), maps.Clone(r.Judgements)
	return out, true
}

func (b *Brain) emitRun(id string, t run.Type, payload func(*fakeRun) any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.runs[id]
	if !ok || r.Text == "" {
		return errors.New("braintest: no such run, or it was not started")
	}
	_, err := r.stream.emit(chat.Type(t), payload(r))
	return err
}

// EmitStep adds a step to a run.
func (b *Brain) EmitStep(id string, step run.Step) error {
	return b.emitRun(id, run.TypeStep, func(*fakeRun) any { return step })
}

// EmitAnswer makes a run give an answer; Run(id).Judgements says what the client made of it. It returns its number.
func (b *Brain) EmitAnswer(id, value string) (number int, err error) {
	err = b.emitRun(id, run.TypeAnswer, func(r *fakeRun) any {
		r.answers++
		number = r.answers
		return run.Answer{Number: number, Value: value}
	})
	return number, err
}

// FinishRun ends a run with its result.
func (b *Brain) FinishRun(id string, result run.Result) error {
	return b.emitRun(id, run.TypeResult, func(*fakeRun) any { return result })
}

// runs is the gRPC service of the runs.
type runs struct {
	brainv2.UnimplementedRunsServer
	controller
}

func (s *runs) StartRun(ctx context.Context, req *brainv2.StartRunRequest) (*brainv2.StartRunResponse, error) {
	if err := s.guard(ctx, req.GetSubject()); err != nil {
		return nil, err
	}
	if req.GetRequestId() == "" {
		return nil, status.Error(codes.InvalidArgument, "request_id is required")
	}
	request := "run\x00" + req.GetSubject() + "\x00" + req.GetRequestId()
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	id, repeated := s.b.requests[request]
	if !repeated {
		id = rand.Text()
		server := httptest.NewUnstartedServer(s.b.runHandler(id))
		server.TLS = s.b.tlsConfig(tls.RequireAndVerifyClientCert)
		server.EnableHTTP2 = true
		server.Config.ErrorLog = discardLog()
		server.StartTLS()
		s.b.runs[id] = &fakeRun{
			server: server, stream: &fakeChat{changed: make(chan struct{})}, upAt: time.Now().Add(s.b.runDelay),
			Run: Run{
				ID: id, Subject: req.GetSubject(), Address: server.Listener.Addr().String(),
				Files: map[string][]byte{}, Judgements: map[int]run.Judgement{},
			},
		}
		s.b.requests[request] = id
	}
	return &brainv2.StartRunResponse{Run: &brainv2.Run{
		RunId: id, Address: s.b.runs[id].Address, EndsAt: timestamppb.New(s.b.runs[id].upAt.Add(time.Hour)),
	}}, nil
}

func (s *runs) EndRun(ctx context.Context, req *brainv2.EndRunRequest) (*brainv2.EndRunResponse, error) {
	if err := s.guard(ctx, req.GetSubject()); err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	r, ok := s.b.runs[req.GetRunId()]
	if !ok || r.Subject != req.GetSubject() || r.Ended {
		return nil, status.Error(codes.NotFound, "no such run")
	}
	r.Ended = true
	return &brainv2.EndRunResponse{Tokens: s.b.runUse.GetTokens(), Cost: s.b.runUse.GetCost()}, nil
}

// runHandler is the API of one run.
func (b *Brain) runHandler(id string) http.Handler {
	mux := http.NewServeMux()
	route := func(method, pattern string, serve func(http.ResponseWriter, *http.Request, *fakeRun)) {
		mux.HandleFunc(method+" "+run.BasePath+"{run}"+pattern, func(w http.ResponseWriter, r *http.Request) {
			b.mu.Lock()
			one, ok := b.runs[r.PathValue("run")]
			ok = ok && one.ID == id && one.Subject == r.Header.Get(chat.HeaderSubject)
			down := ok && (one.Ended || time.Now().Before(one.upAt))
			b.mu.Unlock()
			switch {
			case !ok:
				fail(w, http.StatusNotFound, chat.CodeNotFound)
			case down:
				fail(w, http.StatusConflict, chat.CodeNotUp)
			default:
				serve(w, r, one)
			}
		})
	}
	route("PUT", "/files/{name...}", b.putRunFile)
	route("PUT", "/network", b.joinNetwork)
	route("POST", "/start", b.startRun)
	route("GET", "/events", b.runEvents)
	route("POST", "/answers/{number}", b.judge)
	route("POST", "/stop", b.stopRun)
	return mux
}

func (b *Brain) putRunFile(w http.ResponseWriter, r *http.Request, one *fakeRun) {
	name := r.PathValue("name")
	data, failure := readAll(r.Body, maxRunFile)
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case failure != nil:
		chat.WriteError(w, *failure)
	case name == "" || path.Clean("/"+name) != "/"+name:
		fail(w, http.StatusBadRequest, chat.CodeBadRequest)
	case one.Text != "":
		fail(w, http.StatusConflict, run.CodeStarted)
	default:
		one.Files[name] = data
		w.WriteHeader(http.StatusNoContent)
	}
}

func (b *Brain) joinNetwork(w http.ResponseWriter, r *http.Request, one *fakeRun) {
	var in run.NetworkRequest
	bad := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil || in.WireGuard == ""
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case bad:
		fail(w, http.StatusBadRequest, chat.CodeBadRequest)
	case one.Text != "" && one.Network != in.WireGuard:
		fail(w, http.StatusConflict, run.CodeStarted)
	case b.noNetwork:
		fail(w, http.StatusUnprocessableEntity, chat.CodeNoNetwork)
	default:
		one.Network = in.WireGuard
		w.WriteHeader(http.StatusNoContent)
	}
}

func (b *Brain) startRun(w http.ResponseWriter, r *http.Request, one *fakeRun) {
	var in run.StartRequest
	bad := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil || in.Text == ""
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case bad:
		fail(w, http.StatusBadRequest, chat.CodeBadRequest)
	case one.Text != "":
		fail(w, http.StatusConflict, run.CodeStarted)
	default:
		one.Text = in.Text
		w.WriteHeader(http.StatusAccepted)
	}
}

func (b *Brain) runEvents(w http.ResponseWriter, r *http.Request, one *fakeRun) {
	b.mu.Lock()
	started := one.Text != ""
	b.mu.Unlock()
	if !started {
		fail(w, http.StatusConflict, chat.CodeNotReady)
		return
	}
	b.events(w, r, one.stream)
}

func (b *Brain) judge(w http.ResponseWriter, r *http.Request, one *fakeRun) {
	var in run.JudgeRequest
	bad := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil ||
		in.Judgement != run.Accepted && in.Judgement != run.Rejected && in.Judgement != run.Unknown
	number, err := strconv.Atoi(r.PathValue("number"))
	b.mu.Lock()
	defer b.mu.Unlock()
	before, judged := one.Judgements[number]
	switch {
	case bad:
		fail(w, http.StatusBadRequest, chat.CodeBadRequest)
	case err != nil || number < 1 || number > one.answers:
		fail(w, http.StatusNotFound, chat.CodeNotFound)
	case judged && before != in.Judgement:
		fail(w, http.StatusConflict, chat.CodeConflict)
	default:
		one.Judgements[number] = in.Judgement
		w.WriteHeader(http.StatusAccepted)
	}
}

func (b *Brain) stopRun(w http.ResponseWriter, _ *http.Request, one *fakeRun) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if one.Text == "" {
		fail(w, http.StatusConflict, chat.CodeNotReady)
		return
	}
	one.Stops++
	w.WriteHeader(http.StatusAccepted)
}
