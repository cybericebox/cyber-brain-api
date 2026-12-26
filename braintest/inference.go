package braintest

import (
	"cmp"
	"context"
	"maps"
	"net/url"
	"slices"
	"strconv"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/cybericebox/cyber-brain-api/client"
	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
)

// Roles are the roles of models the fake knows.
var Roles = []string{"conversation", "machines"}

// SetDefaultInference sets the default of the installation; nil: there is none. At the start there is one.
func (b *Brain) SetDefaultInference(in *brainv2.Inference) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.inferenceDefault = in
}

// InferenceKey is the access key the client has stored.
func (b *Brain) InferenceKey() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inferenceKey
}

// SetInferenceCheck makes CheckInference find these problems, by model, and these offered models. At the start every model
// answers.
func (b *Brain) SetInferenceCheck(problems map[string]brainv2.InferenceProblem, offered ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.inferenceProblems, b.inferenceOffered = maps.Clone(problems), slices.Clone(offered)
}

// inference is the gRPC service of the setting.
type inference struct {
	brainv2.UnimplementedInferenceSettingsServer
	controller
}

func (s *inference) enter(ctx context.Context) error {
	if _, err := peerCertificate(ctx); err != nil {
		return err
	}
	return s.scripted()
}

// current is what works now, with the lock held by the caller.
func (b *Brain) current() *brainv2.Inference {
	out := &brainv2.Inference{Source: brainv2.InferenceSource_INFERENCE_SOURCE_NONE}
	switch {
	case b.inferenceSet != nil:
		out = proto.CloneOf(b.inferenceSet)
	case b.inferenceDefault != nil:
		out = proto.CloneOf(b.inferenceDefault)
		out.Source = brainv2.InferenceSource_INFERENCE_SOURCE_DEFAULT
	}
	out.Roles, out.Changeable, out.Revision = Roles, true, strconv.Itoa(b.inferenceRevision)
	return out
}

func refuse(reason client.InferenceReason) error {
	st, err := status.New(codes.InvalidArgument, "the setting is refused").
		WithDetails(&errdetails.ErrorInfo{Reason: string(reason), Domain: "cyber-brain"})
	if err != nil {
		return err
	}
	return st.Err()
}

// changed is the setting with a change, and its key.
func (b *Brain) changed(change *brainv2.InferenceChange) (*brainv2.Inference, string, error) {
	out, key := &brainv2.Inference{}, b.inferenceKey
	if b.inferenceSet != nil {
		out = proto.CloneOf(b.inferenceSet)
	}
	moved := change.Protocol != nil && change.GetProtocol() != out.GetProtocol() ||
		change.BaseUrl != nil && change.GetBaseUrl() != out.GetBaseUrl()
	if change.Protocol != nil {
		out.Protocol = change.GetProtocol()
	}
	if change.BaseUrl != nil {
		out.BaseUrl = change.GetBaseUrl()
	}
	if change.Model != nil {
		out.Model = change.GetModel()
	}
	if change.RoleModels != nil {
		out.RoleModels = change.GetRoleModels().GetModels()
	}
	if change.Preset != nil {
		out.Preset = change.GetPreset()
	}
	if change.AccessKey != nil {
		key = change.GetAccessKey()
	}
	address, err := url.Parse(out.GetBaseUrl())
	switch {
	case out.GetProtocol() == brainv2.InferenceProtocol_INFERENCE_PROTOCOL_UNSPECIFIED:
		return nil, "", refuse(client.InferenceProtocolRequired)
	case out.GetBaseUrl() == "":
		return nil, "", refuse(client.InferenceAddressRequired)
	case err != nil || address.Scheme != "https" || address.Hostname() == "":
		return nil, "", refuse(client.InferenceAddressInvalid)
	case out.GetModel() == "":
		return nil, "", refuse(client.InferenceModelRequired)
	case moved && change.AccessKey == nil:
		return nil, "", refuse(client.InferenceKeyRequired)
	}
	for role := range out.GetRoleModels() {
		if !slices.Contains(Roles, role) {
			return nil, "", refuse(client.InferenceRoleUnknown)
		}
	}
	out.Source, out.KeySet = brainv2.InferenceSource_INFERENCE_SOURCE_CLIENT, key != ""
	return out, key, nil
}

func (b *Brain) revisionIs(want string) error {
	if want != "" && want != strconv.Itoa(b.inferenceRevision) {
		return status.Error(codes.Aborted, "the setting has changed")
	}
	return nil
}

func (s *inference) GetInference(ctx context.Context, _ *brainv2.GetInferenceRequest) (*brainv2.GetInferenceResponse, error) {
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	return &brainv2.GetInferenceResponse{Inference: s.b.current()}, nil
}

func (s *inference) SetInference(ctx context.Context, req *brainv2.SetInferenceRequest) (*brainv2.SetInferenceResponse, error) {
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	if err := s.b.revisionIs(req.GetIfRevision()); err != nil {
		return nil, err
	}
	next, key, err := s.b.changed(cmp.Or(req.GetChange(), &brainv2.InferenceChange{}))
	if err != nil {
		return nil, err
	}
	next.UpdatedAt = timestamppb.Now()
	s.b.inferenceSet, s.b.inferenceKey = next, key
	s.b.inferenceRevision++
	return &brainv2.SetInferenceResponse{Inference: s.b.current()}, nil
}

func (s *inference) ResetInference(ctx context.Context, req *brainv2.ResetInferenceRequest) (*brainv2.ResetInferenceResponse, error) {
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	if err := s.b.revisionIs(req.GetIfRevision()); err != nil {
		return nil, err
	}
	s.b.inferenceSet, s.b.inferenceKey = nil, ""
	s.b.inferenceRevision++
	return &brainv2.ResetInferenceResponse{Inference: s.b.current()}, nil
}

func (s *inference) CheckInference(ctx context.Context, req *brainv2.CheckInferenceRequest) (*brainv2.CheckInferenceResponse, error) {
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	tried := s.b.current()
	if change := req.GetChange(); change != nil && !proto.Equal(change, &brainv2.InferenceChange{}) {
		var err error
		if tried, _, err = s.b.changed(change); err != nil {
			return nil, err
		}
	}
	models := []string{tried.GetModel()}
	for _, model := range tried.GetRoleModels() {
		models = append(models, model)
	}
	slices.Sort(models)
	out := &brainv2.CheckInferenceResponse{OfferedModels: s.b.inferenceOffered}
	for _, model := range slices.Compact(models) {
		if model != "" {
			out.Checks = append(out.Checks, &brainv2.ModelCheck{Model: model, Problem: s.b.inferenceProblems[model]})
		}
	}
	return out, nil
}
