package client

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/cybericebox/cyber-brain-api/chat"
	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
)

// ChatRef is what a client stores about a chat.
type ChatRef struct {
	ID, Subject string
	// Address is where the controller said the chat is served.
	Address string
	// RemoveAt is when the chat is removed for good unless it is used before, as of the answer this came from; zero when the
	// controller did not say.
	RemoveAt time.Time
}

func refOf(subject string, in *brainv2.Chat) ChatRef {
	ref := ChatRef{ID: in.GetChatId(), Subject: subject, Address: in.GetAddress()}
	if in.GetRemoveAt() != nil {
		ref.RemoveAt = in.GetRemoveAt().AsTime()
	}
	return ref
}

// ChatSummary is a chat in a list.
type ChatSummary struct {
	ChatRef
	OpenedAt, ActiveAt time.Time
	// Awake: it counts against the limit of the chats that are awake at once (chat.LimitAwake).
	Awake bool
}

// ListChats gives the chats of the subject, the one used last first. It wakes none.
func (c *Client) ListChats(ctx context.Context, subject string) ([]ChatSummary, error) {
	resp, err := unary(ctx, c, 0, func(ctx context.Context) (*brainv2.ListChatsResponse, error) {
		return c.controller.ListChats(ctx, &brainv2.ListChatsRequest{Subject: subject})
	})
	if err != nil {
		return nil, err
	}
	out := make([]ChatSummary, 0, len(resp.GetChats()))
	for _, one := range resp.GetChats() {
		out = append(out, ChatSummary{
			ChatRef: refOf(subject, one.GetChat()), OpenedAt: one.GetOpenedAt().AsTime(), ActiveAt: one.GetActiveAt().AsTime(),
			Awake: one.GetAwake(),
		})
	}
	return out, nil
}

// OpenOptions describe a new chat.
type OpenOptions struct {
	// RequestID makes a repeat return the same chat; empty takes a random one, good for the retries of this call only.
	RequestID string
	// WithSource: the chat edits a module, put it with Chat.PutSource.
	WithSource bool
}

// OpenChat starts a chat of the subject.
func (c *Client) OpenChat(ctx context.Context, subject string, opts OpenOptions) (*Chat, error) {
	if opts.RequestID == "" {
		opts.RequestID = rand.Text()
	}
	resp, err := unary(ctx, c, c.cfg.WakeTimeout, func(ctx context.Context) (*brainv2.OpenChatResponse, error) {
		return c.controller.OpenChat(ctx, &brainv2.OpenChatRequest{Subject: subject, RequestId: opts.RequestID, WithSource: opts.WithSource})
	})
	if err != nil {
		return nil, err
	}
	return c.Chat(refOf(subject, resp.GetChat()))
}

// WakeChat brings a chat back and returns where it is served now.
func (c *Client) WakeChat(ctx context.Context, subject, chatID string) (ChatRef, error) {
	resp, err := unary(ctx, c, c.cfg.WakeTimeout, func(ctx context.Context) (*brainv2.WakeChatResponse, error) {
		return c.controller.WakeChat(ctx, &brainv2.WakeChatRequest{Subject: subject, ChatId: chatID})
	})
	if err != nil {
		return ChatRef{}, err
	}
	ref := refOf(subject, resp.GetChat())
	ref.ID = chatID
	if err = validAddress(ref.Address); err != nil {
		return ChatRef{}, fmt.Errorf("the controller's answer: %w", err)
	}
	return ref, nil
}

// CloseChat ends a chat; one that is already over is a success.
func (c *Client) CloseChat(ctx context.Context, subject, chatID string) error {
	_, err := unary(ctx, c, 0, func(ctx context.Context) (*brainv2.CloseChatResponse, error) {
		return c.controller.CloseChat(ctx, &brainv2.CloseChatRequest{Subject: subject, ChatId: chatID})
	})
	if errors.Is(err, chat.ErrNotFound) {
		return nil
	}
	return err
}

// ListIdeas suggests modules to start from. None is a normal answer.
func (c *Client) ListIdeas(ctx context.Context) ([]*brainv2.Idea, error) {
	resp, err := unary(ctx, c, 0, func(ctx context.Context) (*brainv2.ListIdeasResponse, error) {
		return c.controller.ListIdeas(ctx, &brainv2.ListIdeasRequest{})
	})
	return resp.GetIdeas(), err
}
