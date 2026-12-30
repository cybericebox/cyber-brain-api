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

// exampleRoles are the made-up roles the fake starts with: "first" falls back to the main model, "second" is left out
// without a model of its own and needs pictures.
func exampleRoles() ([]*brainv2.Role, []*brainv2.RoleGroup) {
	return []*brainv2.Role{
		{
			Key: "first", Group: "group", Title: map[string]string{"en": "First role"}, About: map[string]string{"en": "Does the first thing."},
			WithoutModel: &brainv2.Role_MainModel{MainModel: true},
		},
		{
			Key: "second", Group: "group", Title: map[string]string{"en": "Second role"}, About: map[string]string{"en": "Looks at pictures."},
			WithoutModel: &brainv2.Role_LeftOut{LeftOut: true}, NeedsPictures: true,
		},
	}, []*brainv2.RoleGroup{
		{Key: "group", Title: map[string]string{"en": "A group"}},
	}
}

// SetRoles sets the roles the fake offers and their groups.
func (b *Brain) SetRoles(roles []*brainv2.Role, groups ...*brainv2.RoleGroup) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.inferenceRoles, b.inferenceGroups = slices.Clone(roles), slices.Clone(groups)
}

// knows says whether the fake has a role, with the lock held by the caller.
func (b *Brain) knows(key string) bool {
	return slices.ContainsFunc(b.inferenceRoles, func(r *brainv2.Role) bool { return r.GetKey() == key })
}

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

// InferenceRoleKey is the access key the client has stored for the server of one role.
func (b *Brain) InferenceRoleKey(role string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inferenceRoleKeys[role]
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
	out.Changeable, out.Revision = true, strconv.Itoa(b.inferenceRevision)
	out.RoleList, out.RoleGroups, out.Roles = b.inferenceRoles, b.inferenceGroups, nil
	for _, role := range b.inferenceRoles {
		out.Roles = append(out.Roles, role.GetKey())
	}
	return out
}

func refuse(reason client.InferenceReason, role string) error {
	info := &errdetails.ErrorInfo{Reason: string(reason), Domain: "cyber-brain"}
	if role != "" {
		info.Metadata = map[string]string{"role": role}
	}
	st, err := status.New(codes.InvalidArgument, "the setting is refused").WithDetails(info)
	if err != nil {
		return err
	}
	return st.Err()
}

// wrong says what is missing in a server; role is empty for the one of the setting.
func wrong(protocol brainv2.InferenceProtocol, baseURL, model string, noKey bool, role string) error {
	address, err := url.Parse(baseURL)
	switch {
	case protocol == brainv2.InferenceProtocol_INFERENCE_PROTOCOL_UNSPECIFIED:
		return refuse(client.InferenceProtocolRequired, role)
	case baseURL == "":
		return refuse(client.InferenceAddressRequired, role)
	case err != nil || address.Scheme != "https" || address.Hostname() == "":
		return refuse(client.InferenceAddressInvalid, role)
	case model == "":
		return refuse(client.InferenceModelRequired, role)
	case noKey:
		return refuse(client.InferenceKeyRequired, role)
	}
	return nil
}

// changedRoles puts the servers of the single roles in the place of those there are, and gives their keys.
func (b *Brain) changedRoles(out *brainv2.Inference, servers map[string]*brainv2.RoleServerChange) (map[string]string, error) {
	next, keys := map[string]*brainv2.RoleServer{}, map[string]string{}
	for role, r := range servers {
		old, had := out.GetRoleServers()[role]
		same := had && old.GetProtocol() == r.GetProtocol() && old.GetBaseUrl() == r.GetBaseUrl()
		if !b.knows(role) {
			return nil, refuse(client.InferenceRoleUnknown, role)
		}
		if err := wrong(r.GetProtocol(), r.GetBaseUrl(), r.GetModel(), r.AccessKey == nil && !same, role); err != nil {
			return nil, err
		}
		keys[role] = b.inferenceRoleKeys[role]
		if r.AccessKey != nil {
			keys[role] = r.GetAccessKey()
		}
		next[role] = &brainv2.RoleServer{Protocol: r.GetProtocol(), BaseUrl: r.GetBaseUrl(), Model: r.GetModel(), KeySet: keys[role] != ""}
	}
	out.RoleServers = next
	return keys, nil
}

// changed is the setting with a change, its key and the keys of the single roles.
func (b *Brain) changed(change *brainv2.InferenceChange) (*brainv2.Inference, string, map[string]string, error) {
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
	if err := wrong(out.GetProtocol(), out.GetBaseUrl(), out.GetModel(), moved && change.AccessKey == nil, ""); err != nil {
		return nil, "", nil, err
	}
	for role := range out.GetRoleModels() {
		if !b.knows(role) {
			return nil, "", nil, refuse(client.InferenceRoleUnknown, role)
		}
	}
	roleKeys := b.inferenceRoleKeys
	if change.RoleServers != nil {
		var err error
		if roleKeys, err = b.changedRoles(out, change.GetRoleServers().GetServers()); err != nil {
			return nil, "", nil, err
		}
	}
	for role := range out.GetRoleServers() {
		delete(out.GetRoleModels(), role)
	}
	out.Source, out.KeySet = brainv2.InferenceSource_INFERENCE_SOURCE_CLIENT, key != ""
	return out, key, roleKeys, nil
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
	next, key, roleKeys, err := s.b.changed(cmp.Or(req.GetChange(), &brainv2.InferenceChange{}))
	if err != nil {
		return nil, err
	}
	next.UpdatedAt = timestamppb.Now()
	s.b.inferenceSet, s.b.inferenceKey, s.b.inferenceRoleKeys = next, key, roleKeys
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
	s.b.inferenceSet, s.b.inferenceKey, s.b.inferenceRoleKeys = nil, "", nil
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
		if tried, _, _, err = s.b.changed(change); err != nil {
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
	for _, role := range slices.Sorted(maps.Keys(tried.GetRoleServers())) {
		model := tried.GetRoleServers()[role].GetModel()
		out.Checks = append(out.Checks, &brainv2.ModelCheck{Model: model, Problem: s.b.inferenceProblems[model], Role: role})
	}
	return out, nil
}
