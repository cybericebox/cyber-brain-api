package braintest

import (
	"context"

	"google.golang.org/protobuf/proto"

	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
)

// SetServerState sets what GetServerState answers. At the start there are no limits and nothing is used.
func (b *Brain) SetServerState(state *brainv2.GetServerStateResponse) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state = proto.CloneOf(state)
}

// serverState is the gRPC service of the state.
type serverState struct {
	brainv2.UnimplementedServerStateServer
	controller
}

func (s *serverState) GetServerState(ctx context.Context, _ *brainv2.GetServerStateRequest) (*brainv2.GetServerStateResponse, error) {
	if _, err := peerCertificate(ctx); err != nil {
		return nil, err
	}
	if err := s.scripted(); err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	return proto.CloneOf(s.b.state), nil
}
