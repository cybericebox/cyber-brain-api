package client

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
)

// AccessKey is the key of a server of models. Printing it shows only whether there is one.
type AccessKey string

// String implements fmt.Stringer.
func (k AccessKey) String() string {
	if k == "" {
		return "empty"
	}
	return "set"
}

// Format implements fmt.Formatter: no verb prints the key.
func (k AccessKey) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, k.String()) }

// InferenceChange has what to change in the source of the models. A nil field stays as it is; new(value) sets one.
type InferenceChange struct {
	Protocol *brainv2.InferenceProtocol
	// BaseURL is the address of the server, https. A new address or protocol needs AccessKey in the same change.
	BaseURL   *string
	AccessKey *AccessKey
	// Model serves every role without one of its own.
	Model *string
	// RoleModels takes the place of all models of single roles; an empty map removes them.
	RoleModels map[string]string
	// RoleServers takes the place of the servers of all single roles; an empty map removes them.
	RoleServers map[string]RoleServer
	// Preset is a word of the caller's own, given back as it is.
	Preset *string
}

// RoleServer is a server for one role alone.
type RoleServer struct {
	Protocol brainv2.InferenceProtocol
	BaseURL  string
	// AccessKey nil keeps the key that is stored for the role, which only works with the same address and protocol.
	AccessKey *AccessKey
	Model     string
}

// Format keeps the key out of every way to print a server.
func (r RoleServer) Format(s fmt.State, _ rune) {
	_, _ = fmt.Fprintf(s, "{Protocol:%v BaseURL:%s AccessKey:%s Model:%s}", r.Protocol, r.BaseURL, value(r.AccessKey), r.Model)
}

// Format keeps the key out of every way to print a change.
func (c InferenceChange) Format(s fmt.State, _ rune) {
	_, _ = fmt.Fprintf(s, "{Protocol:%v BaseURL:%s AccessKey:%s Model:%s RoleModels:%v RoleServers:%v Preset:%s}",
		value(c.Protocol), value(c.BaseURL), value(c.AccessKey), value(c.Model), c.RoleModels, c.RoleServers, value(c.Preset))
}

func value[T any](p *T) string {
	if p == nil {
		return "kept"
	}
	return fmt.Sprint(*p)
}

func (c InferenceChange) proto() *brainv2.InferenceChange {
	out := &brainv2.InferenceChange{
		Protocol: c.Protocol, BaseUrl: c.BaseURL, AccessKey: (*string)(c.AccessKey), Model: c.Model, Preset: c.Preset,
	}
	if c.RoleModels != nil {
		out.RoleModels = &brainv2.RoleModels{Models: c.RoleModels}
	}
	if c.RoleServers != nil {
		out.RoleServers = &brainv2.RoleServers{Servers: map[string]*brainv2.RoleServerChange{}}
		for role, r := range c.RoleServers {
			out.RoleServers.Servers[role] = &brainv2.RoleServerChange{
				Protocol: r.Protocol, BaseUrl: r.BaseURL, AccessKey: (*string)(r.AccessKey), Model: r.Model,
			}
		}
	}
	return out
}

// Inference gives where the models come from now. The access key is never in it, only whether there is one. A server that
// knows no such setting answers codes.Unimplemented (status.Code).
func (c *Client) Inference(ctx context.Context) (*brainv2.Inference, error) {
	resp, err := unary(ctx, c, 0, func(ctx context.Context) (*brainv2.GetInferenceResponse, error) {
		return c.inference.GetInference(ctx, &brainv2.GetInferenceRequest{})
	})
	return resp.GetInference(), err
}

// SetInference changes where the models come from, for all chats of this client. ifRevision is the revision the change was
// made on; chat.ErrConflict says that it is another one now. Empty changes whatever is there. InferenceReasonOf says what is
// wrong with a refused change.
func (c *Client) SetInference(ctx context.Context, change InferenceChange, ifRevision string) (*brainv2.Inference, error) {
	resp, err := unary(ctx, c, 0, func(ctx context.Context) (*brainv2.SetInferenceResponse, error) {
		return c.inference.SetInference(ctx, &brainv2.SetInferenceRequest{Change: change.proto(), IfRevision: ifRevision})
	})
	return resp.GetInference(), err
}

// ResetInference removes the setting and its key: the default of the server works again.
func (c *Client) ResetInference(ctx context.Context, ifRevision string) (*brainv2.Inference, error) {
	resp, err := unary(ctx, c, 0, func(ctx context.Context) (*brainv2.ResetInferenceResponse, error) {
		return c.inference.ResetInference(ctx, &brainv2.ResetInferenceRequest{IfRevision: ifRevision})
	})
	return resp.GetInference(), err
}

const checkTimeout = 2 * time.Minute

// CheckInference tries a change out without keeping it. It sends a short request to every model, so it may take a minute
// and cost a little; it is not repeated. An empty change tries what works now.
func (c *Client) CheckInference(ctx context.Context, change InferenceChange) (*brainv2.CheckInferenceResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	resp, err := c.inference.CheckInference(ctx, &brainv2.CheckInferenceRequest{Change: change.proto()})
	return resp, mapRPC(err)
}

// InferenceReason says what is wrong with a change. A server may add reasons.
type InferenceReason string

// The reasons.
const (
	InferenceProtocolRequired  InferenceReason = "PROTOCOL_REQUIRED"
	InferenceAddressRequired   InferenceReason = "ADDRESS_REQUIRED"
	InferenceModelRequired     InferenceReason = "MODEL_REQUIRED"
	InferenceAddressInvalid    InferenceReason = "ADDRESS_INVALID"
	InferenceAddressNotAllowed InferenceReason = "ADDRESS_NOT_ALLOWED"
	InferenceKeyRequired       InferenceReason = "KEY_REQUIRED"
	InferenceKeyInvalid        InferenceReason = "KEY_INVALID"
	InferenceModelInvalid      InferenceReason = "MODEL_INVALID"
	InferencePresetInvalid     InferenceReason = "PRESET_INVALID"
	InferenceRoleUnknown       InferenceReason = "ROLE_UNKNOWN"
)

// InferenceReasonOf says why a change was refused, "" for any other error.
func InferenceReasonOf(err error) InferenceReason {
	return InferenceReason(refusal(err).GetReason())
}

// InferenceRoleOf says which role a refused change is wrong for, "" when it is not about a single role.
func InferenceRoleOf(err error) string { return refusal(err).GetMetadata()["role"] }

func refusal(err error) *errdetails.ErrorInfo {
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.InvalidArgument {
		return nil
	}
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok {
			return info
		}
	}
	return nil
}
