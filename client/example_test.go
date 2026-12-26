package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/cybericebox/cyber-brain-api/chat"
	"github.com/cybericebox/cyber-brain-api/client"
	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
)

// These examples need a Cyber Brain, so they are compiled and not run. The program of examples/module, which has the same
// steps, is run by its test.

func ExampleEnroll() {
	ctx := context.Background()
	const address = "brain.example:443"
	credentials, err := client.Enroll(ctx, client.EnrollConfig{ControllerAddress: address, Token: os.Getenv("BRAIN_TOKEN")})
	if err != nil {
		log.Fatal(err) // chat.ErrUnauthenticated: the token is wrong or used up
	}
	// Store the credentials as a secret here: the token does not work twice.
	c, err := client.New(client.Config{ControllerAddress: address, Credentials: credentials})
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = c.Close() }()
}

// Call it from time to time, for example once a day.
func ExampleClient_Renew() {
	renew := func(ctx context.Context, c *client.Client, address string, credentials client.Credentials,
		store func(client.Credentials) error, use func(*client.Client),
	) error {
		due, err := credentials.RenewDue(time.Now())
		if err != nil || !due {
			return err
		}
		renewed, err := c.Renew(ctx)
		if err != nil {
			return err // try again later: the old certificate still works
		}
		if err = store(renewed); err != nil {
			return err
		}
		// c keeps the old certificate: make a new client, and close c when its calls have ended.
		next, err := client.New(client.Config{ControllerAddress: address, Credentials: renewed})
		if err != nil {
			return err
		}
		use(next)
		return nil
	}
	_ = renew
}

// Follow a chat from the last event that was stored, and wake it only while somebody reads it.
func ExampleChat_Events() {
	follow := func(ctx context.Context, ch *client.Chat, lastSeq uint64, handle func(chat.Event), somebodyIsReading func() bool) error {
		for {
			var failure error
			for event, err := range ch.Events(ctx, lastSeq) {
				if err != nil {
					failure = err
					break
				}
				handle(event)
				lastSeq = event.Seq // store it: the next reading goes on after it
			}
			switch {
			case failure == nil:
				return nil // the chat is closed, or ctx ended
			case errors.Is(failure, chat.ErrAsleep) || errors.Is(failure, chat.ErrUnreachable):
				if !somebodyIsReading() {
					return nil // let it sleep
				}
				if err := ch.Wake(ctx); err != nil {
					return err // chat.ErrNotFound: the chat is gone for good
				}
			default:
				return failure
			}
		}
	}
	_ = follow
}

// Edit a module that exists. The format is the one the module archive was made in.
func ExampleChat_PutSource() {
	edit := func(ctx context.Context, c *client.Client, format string) error {
		ch, err := c.OpenChat(ctx, "person-1", client.OpenOptions{WithSource: true})
		if err != nil {
			return err
		}
		source, err := client.FileSource(format, "module.zip")
		if err != nil {
			return err
		}
		if err = ch.PutSource(ctx, source); err != nil {
			return err
		}
		return ch.Send(ctx, "Add a second task about sessions", "")
	}
	_ = edit
}

// Tell the person which limit refused a new chat.
func ExampleLimitOf() {
	open := func(ctx context.Context, c *client.Client) {
		_, err := c.OpenChat(ctx, "person-1", client.OpenOptions{})
		switch limit, most := client.LimitOf(err); limit {
		case chat.LimitChats:
			fmt.Printf("you have %d chats: close one\n", most)
		case chat.LimitAwake:
			fmt.Printf("%d chats are awake: close one or wait until one sleeps\n", most)
		case chat.LimitDisk:
			fmt.Println("no room for another chat now")
		}
	}
	_ = open
}

// Take the models from a server of your own choice.
func ExampleClient_SetInference() {
	choose := func(ctx context.Context, c *client.Client, accessKey string) error {
		current, err := c.Inference(ctx) // what works now; never the key
		if err != nil {
			return err
		}
		protocol, key := brainv2.InferenceProtocol_INFERENCE_PROTOCOL_ANTHROPIC, client.AccessKey(accessKey)
		change := client.InferenceChange{
			Protocol: &protocol, BaseURL: new("https://models.example.com"), AccessKey: &key, Model: new("large-model"),
		}
		tried, err := c.CheckInference(ctx, change) // one short request to every model
		if err != nil {
			return err // client.InferenceReasonOf says which field is wrong
		}
		for _, check := range tried.GetChecks() {
			if check.GetProblem() != 0 {
				return fmt.Errorf("%s: %s", check.GetModel(), check.GetProblem())
			}
		}
		_, err = c.SetInference(ctx, change, current.GetRevision())
		return err // chat.ErrConflict: somebody else changed it meanwhile
	}
	_ = choose
}
