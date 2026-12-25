package braintest_test

import (
	"io"
	"testing"

	"github.com/cybericebox/cyber-brain-api/braintest"
	"github.com/cybericebox/cyber-brain-api/client"
)

// The example of the README. It is a test and not an Example function because the fake needs the t of a test.
func TestYourCode(t *testing.T) {
	ctx := t.Context()
	brain := braintest.Start(t) // stops with the test
	credentials, err := client.Enroll(ctx, client.EnrollConfig{
		ControllerAddress: brain.ControllerAddress, CAPEM: brain.CAPEM, Token: brain.Token,
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(client.Config{ControllerAddress: brain.ControllerAddress, Credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()

	// Your code opens a chat and says something.
	ch, err := c.OpenChat(ctx, "person-1", client.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err = ch.Send(ctx, "a module", ""); err != nil {
		t.Fatal(err)
	}

	// The test sees what the chat was told, and plays its answers.
	if state, _ := brain.Chat(ch.Ref().ID); state.Messages[0].Text != "a module" {
		t.Fatalf("%+v", state)
	}
	if err = brain.SetArchive(ch.Ref().ID, "module.zip", "example/1", []byte("the archive")); err != nil {
		t.Fatal(err)
	}
	brain.Sleep(ch.Ref().ID) // the next action has to wake it
	archive, err := ch.Archive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = archive.Close() }()
	if data, err := io.ReadAll(archive); err != nil || string(data) != "the archive" {
		t.Fatalf("%q %v", data, err)
	}
}
