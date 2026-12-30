package client

import (
	"context"

	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
)

// ServerState gives the version of the server, its limits and how much of them is used. They belong to the installation and
// cannot be changed here. A server without it answers codes.Unimplemented.
func (c *Client) ServerState(ctx context.Context) (*brainv2.GetServerStateResponse, error) {
	return unary(ctx, c, 0, func(ctx context.Context) (*brainv2.GetServerStateResponse, error) {
		return c.state.GetServerState(ctx, &brainv2.GetServerStateRequest{})
	})
}
