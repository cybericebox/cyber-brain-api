package client

import (
	"context"

	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
)

// ListCreationEvents gives what creating modules took, after the mark of the last answer (empty: from the start). Store the
// events and the new mark together. limit 0 leaves it to the server.
func (c *Client) ListCreationEvents(ctx context.Context, after string, limit int32) (*brainv2.ListCreationEventsResponse, error) {
	return unary(ctx, c, 0, func(ctx context.Context) (*brainv2.ListCreationEventsResponse, error) {
		return c.statistics.ListCreationEvents(ctx, &brainv2.ListCreationEventsRequest{After: after, Limit: limit})
	})
}
